package cli

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/hungovercoders/apic/internal/runner"
)

// maxJobs is the most targets --jobs runs at once: past this a run is a
// load test, which is another tool's job, and a careless one is a
// denial of service on whatever it points at.
const maxJobs = 64

// jobEvent is one result of a job, as RunAll reported it.
type jobEvent struct {
	res *runner.Result
	err error
}

// jobOutcome is what one target's run produced.
type jobOutcome struct {
	ran     bool
	events  []jobEvent
	results []*runner.Result
	err     error
}

func (o *jobOutcome) ok() bool { return o.err == nil && allOK(o.results) }

// runJobs runs each target as a job of its own, --jobs of them at a
// time, and prints their results in the order the targets were given.
//
// A job shares nothing with the others: it runs on a runner of its own,
// whose session and cookies are a copy of what is on disk, so what one
// captures neither reaches another nor the session file, and no two
// jobs write the same thing. A target's own requests still run in
// order, so a file is a flow as it is without --jobs.
//
// Without --keep-going a failed job lets the ones already running
// finish and starts no more.
func (j *runJob) runJobs(ctx context.Context, r *runner.Runner, args []string) ([]*runner.Result, error) {
	outcomes := make([]jobOutcome, len(args))
	done := make([]chan struct{}, len(args))
	for i := range done {
		done[i] = make(chan struct{})
	}
	// The runners are built here, before any job starts: building one
	// sets what a running one reads.
	runners := make([]*runner.Runner, len(args))
	for i := range args {
		jr, err := j.jobRunner(r)
		if err != nil {
			return nil, err
		}
		runners[i] = jr
	}
	var stop atomic.Bool
	slots := make(chan struct{}, j.f.jobs)
	go func() {
		for i, target := range args {
			slots <- struct{}{}
			if stop.Load() || ctx.Err() != nil {
				close(done[i])
				<-slots
				continue
			}
			go func() {
				defer func() { close(done[i]); <-slots }()
				outcomes[i] = runOneJob(ctx, runners[i], target)
				if !outcomes[i].ok() && !j.f.keepGoing {
					stop.Store(true)
				}
			}()
		}
	}()

	var all []*runner.Result
	var firstErr error
	skipped := 0
	for i := range args {
		<-done[i]
		o := &outcomes[i]
		if !o.ran {
			skipped++
			continue
		}
		for _, e := range o.events {
			j.onResult(e.res, e.err)
		}
		all = append(all, o.results...)
		if o.err != nil && firstErr == nil {
			firstErr = o.err
		}
	}
	if skipped > 0 && j.human() {
		fmt.Fprintf(j.a.Stdout, "\n%d of %d targets not run after a failure (--keep-going runs them all)\n", skipped, len(args))
	}
	return all, firstErr
}

// jobRunner is a runner for one job: the run's flags, and a session and
// a cookie jar that are copies, written nowhere.
func (j *runJob) jobRunner(r *runner.Runner) (*runner.Runner, error) {
	jr, err := j.a.runnerFor(r.Project, func(o *runner.Options) {
		o.NoHistory = true
		if r.Session != nil {
			o.Session = r.Session.Snapshot()
		}
		if r.Jar != nil {
			o.CookieJar = r.Jar.Snapshot()
		}
	})
	if err != nil {
		return nil, err
	}
	j.configure(jr)
	// Several jobs cannot share the terminal: no retry progress, and no
	// sign-in that needs a person.
	jr.Progress, jr.Interactive = nil, false
	return jr, nil
}

func runOneJob(ctx context.Context, jr *runner.Runner, target string) jobOutcome {
	o := jobOutcome{ran: true}
	reqs, err := targets(jr, []string{target})
	if err != nil {
		o.err = err
		return o
	}
	jr.OnResult = func(res *runner.Result, err error) { o.events = append(o.events, jobEvent{res, err}) }
	o.results, o.err = jr.RunAll(ctx, reqs)
	return o
}
