package source

import (
	"context"
	"os"
	"os/exec"
	"time"
)

// GitRunner runs one git command in dir with extra environment entries and
// returns its combined stdout+stderr.
type GitRunner interface {
	Run(ctx context.Context, dir string, env []string, args ...string) (output []byte, err error)
}

type execGit struct{}

// NewExecGit returns a GitRunner that runs the `git` binary.
func NewExecGit() GitRunner { return execGit{} }

func (execGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	base := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=", "SSH_ASKPASS=", // no password dialogs on a desktop
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
	)
	cmd.Env = append(base, env...)
	cmd.WaitDelay = 5 * time.Second
	return cmd.CombinedOutput()
}
