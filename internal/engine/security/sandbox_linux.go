//go:build linux

package security

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	linuxIsolationOnce   sync.Once
	linuxIsolationBinary string
	linuxIsolationStatus WorkspaceIsolationStatus
)

func DetectWorkspaceIsolation() WorkspaceIsolationStatus {
	linuxIsolationOnce.Do(func() {
		binary, err := exec.LookPath("bwrap")
		if err != nil {
			linuxIsolationStatus = WorkspaceIsolationStatus{
				Mode: "host", Detail: "bubblewrap is unavailable; commands require explicit host-execution approval.",
			}
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		probe := exec.CommandContext(ctx, binary,
			"--die-with-parent", "--new-session", "--ro-bind", "/", "/",
			"--proc", "/proc", "--dev", "/dev", "/bin/true",
		)
		if err := probe.Run(); err != nil {
			linuxIsolationStatus = WorkspaceIsolationStatus{
				Mode: "host", Detail: "bubblewrap could not create a user namespace; commands require explicit host-execution approval.",
			}
			return
		}
		linuxIsolationBinary = binary
		linuxIsolationStatus = WorkspaceIsolationStatus{
			Available: true,
			Enforced:  true,
			Mode:      "bubblewrap",
			Detail:    "bubblewrap workspace sandbox: the project/runtime are writable, HOME is hidden, and the network namespace is disabled unless separately approved.",
		}
	})
	return linuxIsolationStatus
}

func (sc *SandboxedCommand) applySandbox(_ string) error {
	status := DetectWorkspaceIsolation()
	if !status.Available {
		return fmt.Errorf("%s", status.Detail)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve user home for workspace sandbox: %w", err)
	}
	home = filepath.Clean(home)
	args := []string{
		"--die-with-parent", "--new-session",
		"--unshare-user", "--unshare-pid", "--unshare-uts", "--unshare-ipc",
		"--cap-drop", "ALL",
		"--ro-bind", "/", "/",
	}
	args = append(args, linuxSocketDirMounts(sc.config.AllowNetwork)...)
	args = append(args, "--tmpfs", home)
	if !sc.config.AllowNetwork {
		args = append(args, "--unshare-net")
	}
	if pathWithinLinux(sc.workDir, home) {
		relative, _ := filepath.Rel(home, sc.workDir)
		current := home
		if relative != "." {
			parts := strings.Split(relative, string(os.PathSeparator))
			for _, part := range parts {
				current = filepath.Join(current, part)
				args = append(args, "--dir", current)
			}
		}
	}
	args = append(args,
		"--bind", sc.workDir, sc.workDir,
		"--bind", sc.runtimeDir, sc.runtimeDir,
	)
	if pointer := gitPointerFile(sc.workDir); pointer != "" {
		args = append(args, "--ro-bind", pointer, pointer)
	}
	args = append(args,
		"--proc", "/proc", "--dev", "/dev",
		"--chdir", sc.cmd.Dir,
		sc.cmd.Path,
	)
	args = append(args, sc.cmd.Args[1:]...)
	original := sc.cmd
	wrapped := exec.CommandContext(sc.ctx, linuxIsolationBinary, args...)
	wrapped.Dir = original.Dir
	wrapped.Env = original.Env
	sc.cmd = wrapped
	sc.mode = status.Mode
	return nil
}

// linuxSocketDirMounts hides the directories where services listen on Unix
// sockets. A read-only mount does not stop a connection, and systemd, D-Bus or
// Docker would run a command outside the sandbox. These mounts go before the
// workspace ones, which may lie below /tmp.
func linuxSocketDirMounts(allowNetwork bool) []string {
	var args []string
	for _, dir := range []string{
		"/run", "/var/run", "/tmp", "/var/tmp",
		"/var/snap/lxd", "/var/lib/lxd", "/var/lib/incus", // their groups are as good as root
	} {
		if info, err := os.Lstat(dir); err == nil && info.IsDir() { // /var/run is usually a link to /run
			args = append(args, "--tmpfs", dir)
		}
	}
	if allowNetwork {
		// systemd-resolved and NetworkManager keep resolv.conf below /run.
		if target, err := filepath.EvalSymlinks("/etc/resolv.conf"); err == nil && pathWithinLinux(target, "/run") {
			args = append(args, "--ro-bind", target, target)
		}
	}
	return args
}

func pathWithinLinux(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
