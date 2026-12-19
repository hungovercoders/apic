package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// RecordedFile says what each episode was built from the last time it
// was: its name against the fingerprint of its shot list, its lesson's
// title and the lesson blocks its clips set up with. The videos are not
// committed, so this is the only record the repository has of them. A
// build writes an episode's line; `-check` and a test fail when a line
// no longer matches, which is a shot list or a lesson changed with the
// video left as it was.
const RecordedFile = EpisodesDir + "/recorded.json"

// fingerprint is a short hash of what an episode is built from, each part
// length-prefixed so two parts cannot run together into a third.
func fingerprint(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Recorded reads RecordedFile; a repository without one has recorded
// nothing.
func Recorded(root string) (map[string]string, error) {
	data, err := os.ReadFile(filepath.Join(root, RecordedFile)) //nolint:gosec // a file of this repository
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	rec := map[string]string{}
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("%s: %w", RecordedFile, err)
	}
	return rec, nil
}

// Stamp records the episodes as built from what they are now, leaving
// the other episodes' lines alone.
func Stamp(root string, eps []*Episode) error {
	rec, err := Recorded(root)
	if err != nil {
		return err
	}
	for _, ep := range eps {
		rec[ep.Name] = ep.Fingerprint
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, RecordedFile), append(data, '\n'), 0o644) //nolint:gosec // a committed file, meant to be read
}

// Stale reports each episode whose recording is not of what the episode
// is now, and returns how many there are.
func Stale(root string, eps []*Episode, w io.Writer) (int, error) {
	rec, err := Recorded(root)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, ep := range eps {
		switch got, ok := rec[ep.Name]; {
		case !ok:
			_, _ = fmt.Fprintf(w, "%s: never recorded: build it with `task episodes`, or `go run ./scripts/episodes -only %s`\n", ep.Name, ep.Name)
			n++
		case got != ep.Fingerprint:
			_, _ = fmt.Fprintf(w, "%s: stale: its shot list or its lesson changed since it was recorded; rebuild it with `go run ./scripts/episodes -only %s`, upload the new video, and commit %s\n", ep.Name, ep.Name, RecordedFile)
			n++
		}
	}
	return n, nil
}
