package git

import (
	"context"
	"github.com/ginkida/gokin-studio/internal/engine/wsl"
	"os/exec"
)

func newCommand(workDir string, args ...string) *exec.Cmd {
	return newCommandContext(context.Background(), workDir, args...)
}

func newCommandContext(ctx context.Context, workDir string, args ...string) *exec.Cmd {
	safeArgs, err := SafeArgs(ctx, workDir, args...)
	cmd := exec.CommandContext(ctx, "git", safeArgs...)
	cmd.Dir = workDir
	// Inert for every non-WSL directory, which is every directory off Windows.
	wsl.ApplyGit(cmd, workDir, append([]string{"git"}, safeArgs...))
	if err != nil {
		cmd.Err = err // surfaces when the command starts, so nothing runs
	}
	return cmd
}
