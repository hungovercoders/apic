// apic trust: the user's own approval for a project to run commands.

package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/hungovercoders/apic/internal/project"
	"github.com/hungovercoders/apic/internal/runner"
)

type trustResult struct {
	Project string `json:"project"`
	Trusted bool   `json:"trusted"`
	Changed bool   `json:"changed"`
	File    string `json:"file"`
}

func (a *App) trustCmd() *cobra.Command {
	var revoke, show bool
	cmd := &cobra.Command{
		Use:   "trust",
		Short: "Approve this project to run the commands its # @auth exec lines name",
		Long: `A request file can ask for a command's output as its token with
"# @auth exec". That runs a program on your machine, so two things must
agree to it: the project, with auth.allowExec: true in apic.yaml, and you,
with apic trust. Your approval is kept under your own configuration
directory (APIC_CONFIG_DIR, or the system's), keyed by the project's path,
where nothing a project ships can reach it: cloning a repository never
approves it.

Read the project's "# @auth exec" lines, and auth.default in apic.yaml,
before approving it: they are the commands the approval lets run. --revoke takes the approval
back, and --show reports it without changing anything.

Where nobody can run this, a CI job say, set APIC_ALLOW_EXEC=1 in the
environment instead: it approves every project that process runs.`,
		Example: `  apic trust
  apic trust -C api
  apic trust --show --json
  apic trust --revoke`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if revoke && show {
				return runner.Usage(runner.CodeFlag, "--revoke and --show cannot be used together")
			}
			p, err := a.loadProject()
			if err != nil {
				return err
			}
			res := trustResult{}
			if res.File, err = project.TrustPath(); err != nil {
				return runner.Usage(runner.CodeProject, "trust: "+err.Error())
			}
			if show {
				res.Project, res.Trusted = project.TrustKey(p.Root), project.ExecTrustListed(p.Root)
			} else {
				if res.Project, res.Changed, err = project.SetExecTrust(p.Root, !revoke); err != nil {
					return runner.Usage(runner.CodeProject, "trust: "+err.Error())
				}
				res.Trusted = !revoke
			}
			if a.g.json {
				return a.writeJSON(res)
			}
			switch {
			case show && res.Trusted:
				fmt.Fprintf(a.Stdout, "%s is trusted to run # @auth exec commands\n", res.Project)
			case show:
				fmt.Fprintf(a.Stdout, "%s is not trusted to run # @auth exec commands (apic trust approves it)\n", res.Project)
			case revoke && res.Changed:
				fmt.Fprintf(a.Stdout, "%s is no longer trusted to run # @auth exec commands\n", res.Project)
			case revoke:
				fmt.Fprintf(a.Stdout, "%s was not trusted; nothing to revoke\n", res.Project)
			case res.Changed:
				fmt.Fprintf(a.Stdout, "%s is now trusted to run # @auth exec commands (apic trust --revoke takes it back)\n", res.Project)
				if !p.Config.Auth.AllowExec {
					fmt.Fprintln(a.Stdout, theme.Dim.Render("the project has not asked to: apic.yaml also needs auth.allowExec: true"))
				}
			default:
				fmt.Fprintf(a.Stdout, "%s was already trusted\n", res.Project)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&revoke, "revoke", false, "take the approval back")
	cmd.Flags().BoolVar(&show, "show", false, "report whether the project is approved, changing nothing")
	return cmd
}
