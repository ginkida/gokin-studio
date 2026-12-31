package tools

import (
	"context"
	"github.com/ginkida/gokin-studio/internal/engine/git"
	"github.com/ginkida/gokin-studio/internal/engine/wsl"
	"os/exec"
)

// newGitCommand disables repository-controlled executable hooks for all Git
// operations initiated by the agent. User-authored hooks are code execution,
// not part of the requested Git operation, and must never run implicitly.
// The other programs repository-local configuration can name (core.fsmonitor,
// filter and diff drivers, ...) are disabled for the same reason: see
// git.SafeArgs.
func newGitCommand(ctx context.Context, workDir string, args ...string) *exec.Cmd {
	safeArgs, err := git.SafeArgs(ctx, workDir, args...)
	cmd := exec.CommandContext(ctx, "git", safeArgs...)
	cmd.Dir = workDir
	// Inert for every non-WSL directory, which is every directory off Windows.
	wsl.ApplyGit(cmd, workDir, append([]string{"git"}, safeArgs...))
	if err != nil {
		cmd.Err = err // surfaces when the command starts, so nothing runs
	}
	return cmd
}
