//go:build linux

package security

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runLinuxSandboxTestCommand(t *testing.T, workspace, command string, config SandboxConfig) *SandboxResult {
	t.Helper()
	if status := DetectWorkspaceIsolation(); !status.Available {
		t.Skip(status.Detail)
	}
	isolated, err := NewSandboxedCommand(t.Context(), workspace, command, config)
	if err != nil {
		t.Fatal(err)
	}
	return isolated.Run(20 * time.Second)
}

// Services listen in /run and /tmp; a read-only bind leaves them connectable.
func TestLinuxWorkspaceSandboxHidesServiceSockets(t *testing.T) {
	workspace := t.TempDir()
	var checks []string
	for _, parent := range []string{"/run", "/tmp"} {
		dir, err := os.MkdirTemp(parent, "gokin-sandbox-sock-")
		if err != nil {
			if parent == "/run" { // needs root; the mount check below still applies
				continue
			}
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		socket := filepath.Join(dir, "s")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		checks = append(checks, "if [ -S "+socket+" ]; then echo "+socket+"; exit 41; fi")
	}
	checks = append(checks,
		"for s in /run/user/*/bus /run/dbus/system_bus_socket /run/systemd/private /run/docker.sock /var/run/docker.sock /var/snap/lxd/common/lxd/unix.socket /var/lib/lxd/unix.socket /var/lib/incus/unix.socket; do if [ -e $s ]; then echo $s; exit 42; fi; done",
		"echo ok > file.txt && echo ok > \"$TMPDIR/file.txt\"")
	for _, network := range []bool{false, true} {
		config := DefaultSandboxConfig()
		config.AllowNetwork = network
		result := runLinuxSandboxTestCommand(t, workspace, strings.Join(checks, "\n"), config)
		if result.Error != nil || result.ExitCode != 0 {
			t.Fatalf("network=%v: %+v, stdout=%s, stderr=%s", network, result, result.Stdout, result.Stderr)
		}
	}
}

func TestLinuxWorkspaceSandboxKeepsResolverWithNetwork(t *testing.T) {
	target, err := filepath.EvalSymlinks("/etc/resolv.conf")
	if err != nil {
		t.Skip("no resolv.conf")
	}
	config := DefaultSandboxConfig()
	config.AllowNetwork = true
	result := runLinuxSandboxTestCommand(t, t.TempDir(), "cat /etc/resolv.conf >/dev/null", config)
	if result.Error != nil || result.ExitCode != 0 {
		t.Fatalf("%s is unreadable: %+v, stderr=%s", target, result, result.Stderr)
	}
}

func TestLinuxWorkspaceSandboxProtectsWorktreePointer(t *testing.T) {
	workspace := t.TempDir()
	pointer := filepath.Join(workspace, ".git")
	if err := os.WriteFile(pointer, []byte("gitdir: /original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := runLinuxSandboxTestCommand(t, workspace,
		"echo changed > .git; mv .git moved; rm -f .git; echo fine > ordinary.txt", DefaultSandboxConfig())
	if result.Error != nil || result.ExitCode != 0 {
		t.Fatalf("ordinary write failed: %+v, stderr=%s", result, result.Stderr)
	}
	if data, err := os.ReadFile(pointer); err != nil || string(data) != "gitdir: /original\n" {
		t.Fatalf(".git was replaced: %q, %v", data, err)
	}
}
