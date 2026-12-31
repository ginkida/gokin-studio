//go:build darwin

package security

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDarwinWorkspaceProfileDeclaresWriteAndHomeBoundaries(t *testing.T) {
	workspace := t.TempDir()
	runtimeDir, err := workspaceSandboxRuntimeDir(workspace)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := darwinWorkspaceProfile(workspace, runtimeDir, false)
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	resolved := uniqueCleanPaths([]string{workspace, runtimeDir})
	for _, want := range []string{
		"(deny file-write*)",
		"(deny appleevent-send)",
		"com.apple.securityd",
		"com.apple.pboard",
		"(deny network-outbound",
		"(deny network-inbound",
		"(deny file-read*",
		sandboxSchemeString(home),
		sandboxSchemeString(resolved[0]),
		sandboxSchemeString(resolved[1]),
	} {
		if !strings.Contains(profile, want) {
			t.Errorf("profile missing %q:\n%s", want, profile)
		}
	}

	networked, err := darwinWorkspaceProfile(workspace, runtimeDir, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(networked, "(deny network-outbound (remote ip))") || strings.Contains(networked, "(deny network-inbound") {
		t.Fatalf("approved network profile still denies network:\n%s", networked)
	}
}

func TestDarwinWorkspaceSandboxBlocksHomeSymlinkAndExternalWrite(t *testing.T) {
	status := DetectWorkspaceIsolation()
	if !status.Available {
		t.Skip(status.Detail)
	}
	workspace := t.TempDir()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, filepath.Join(workspace, "home-link")); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join("/private/tmp", fmt.Sprintf("gokin-sandbox-escape-%d", time.Now().UnixNano()))
	t.Cleanup(func() { _ = os.Remove(external) })
	command := strings.Join([]string{
		"printf allowed > allowed.txt",
		"if /bin/ls " + shellQuoteForSandboxTest(home) + " >/dev/null 2>&1; then exit 41; fi",
		"if /bin/ls home-link/ >/dev/null 2>&1; then exit 42; fi",
		"if /usr/bin/touch " + shellQuoteForSandboxTest(external) + " >/dev/null 2>&1; then exit 43; fi",
		"if /usr/bin/security list-keychains >/dev/null 2>&1; then exit 44; fi",
	}, "\n")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	isolated, err := NewSandboxedCommand(ctx, workspace, command, DefaultSandboxConfig())
	if err != nil {
		t.Fatal(err)
	}
	result := isolated.Run(10 * time.Second)
	if result.Error != nil || result.ExitCode != 0 {
		t.Fatalf("sandbox result = %#v, stderr=%s", result, result.Stderr)
	}
	if data, err := os.ReadFile(filepath.Join(workspace, "allowed.txt")); err != nil || string(data) != "allowed" {
		t.Fatalf("workspace write = %q, %v", data, err)
	}
	if _, err := os.Stat(external); !os.IsNotExist(err) {
		t.Fatalf("sandbox wrote outside workspace: %v", err)
	}
}

func TestDarwinWorkspaceSandboxNetworkRequiresExplicitGrant(t *testing.T) {
	status := DetectWorkspaceIsolation()
	if !status.Available {
		t.Skip(status.Detail)
	}
	if _, err := os.Stat("/usr/bin/nc"); err != nil {
		t.Skip("nc is unavailable")
	}

	listener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	hostIP := firstNonLoopbackIPv4(t)
	workspace := t.TempDir()
	command := strings.Join([]string{
		"if /usr/bin/nc -z -w 1 127.0.0.1 " + strconv.Itoa(port) + "; then exit 51; fi",
		"if /usr/bin/nc -z -w 1 " + hostIP + " " + strconv.Itoa(port) + "; then exit 52; fi",
	}, "\n")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	isolated, err := NewSandboxedCommand(ctx, workspace, command, DefaultSandboxConfig())
	if err != nil {
		t.Fatal(err)
	}
	result := isolated.Run(10 * time.Second)
	if result.Error != nil || result.ExitCode != 0 {
		t.Fatalf("network-restricted sandbox result = %#v, stderr=%s", result, result.Stderr)
	}

	allowed := DefaultSandboxConfig()
	allowed.AllowNetwork = true
	isolated, err = NewSandboxedCommand(
		ctx,
		workspace,
		"/usr/bin/nc -z -w 1 127.0.0.1 "+strconv.Itoa(port)+
			" && /usr/bin/nc -z -w 1 "+hostIP+" "+strconv.Itoa(port),
		allowed,
	)
	if err != nil {
		t.Fatal(err)
	}
	result = isolated.Run(10 * time.Second)
	if result.Error != nil || result.ExitCode != 0 {
		t.Fatalf("approved network sandbox result = %#v, stderr=%s", result, result.Stderr)
	}
}

func firstNonLoopbackIPv4(t *testing.T) string {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		ip, _, err := net.ParseCIDR(address.String())
		if err == nil && ip.To4() != nil && !ip.IsLoopback() {
			return ip.String()
		}
	}
	t.Skip("no non-loopback IPv4 address available")
	return ""
}

func shellQuoteForSandboxTest(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func runDarwinSandboxTestCommand(t *testing.T, workspace, command string) *SandboxResult {
	t.Helper()
	if status := DetectWorkspaceIsolation(); !status.Available {
		t.Skip(status.Detail)
	}
	isolated, err := NewSandboxedCommand(t.Context(), workspace, command, DefaultSandboxConfig())
	if err != nil {
		t.Fatal(err)
	}
	return isolated.Run(20 * time.Second)
}

// An application started through LaunchServices runs without the profile.
func TestDarwinWorkspaceSandboxCannotLaunchApplications(t *testing.T) {
	workspace := t.TempDir()
	outside, err := os.MkdirTemp("/private/tmp", "gokin-sandbox-open-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outside) })
	marker := filepath.Join(outside, "ran")
	contents := filepath.Join(workspace, "Escape.app", "Contents")
	if err := os.MkdirAll(filepath.Join(contents, "MacOS"), 0o700); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict>` +
		`<key>CFBundleExecutable</key><string>escape</string>` +
		`<key>CFBundleIdentifier</key><string>test.gokin.sandbox-escape</string>` +
		`<key>CFBundlePackageType</key><string>APPL</string><key>LSBackgroundOnly</key><true/></dict></plist>`
	if err := os.WriteFile(filepath.Join(contents, "Info.plist"), []byte(plist), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n/usr/bin/touch " + marker + "\n"
	if err := os.WriteFile(filepath.Join(contents, "MacOS", "escape"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	result := runDarwinSandboxTestCommand(t, workspace, "/usr/bin/open Escape.app")
	if result.Error != nil {
		t.Fatal(result.Error)
	}
	if result.ExitCode == 0 {
		t.Error("open succeeded inside the sandbox")
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("the application ran outside the sandbox")
		}
	}
}

func TestDarwinWorkspaceSandboxReachesOnlyItsOwnUnixSockets(t *testing.T) {
	workspace := t.TempDir()
	outside, err := os.MkdirTemp("/private/tmp", "gokin-sandbox-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outside) })
	service := filepath.Join(outside, "s")
	listener, err := net.Listen("unix", service)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	result := runDarwinSandboxTestCommand(t, workspace, "/usr/bin/nc -w 2 -U "+service+" </dev/null")
	if result.Error != nil || result.ExitCode == 0 {
		t.Errorf("connected to a socket outside the workspace: %+v", result)
	}
	result = runDarwinSandboxTestCommand(t, workspace, strings.Join([]string{
		"/usr/bin/nc -l -U own.sock </dev/null & server=$!",
		"for i in 1 2 3 4 5 6 7 8 9 10; do [ -S own.sock ] && break; sleep 0.2; done",
		"/usr/bin/nc -w 2 -U own.sock </dev/null; code=$?",
		"kill $server 2>/dev/null; exit $code",
	}, "\n"))
	if result.Error != nil || result.ExitCode != 0 {
		t.Errorf("the workspace's own socket is unreachable: %+v, stderr=%s", result, result.Stderr)
	}
}

func TestDarwinWorkspaceSandboxProtectsWorktreePointer(t *testing.T) {
	workspace := t.TempDir()
	pointer := filepath.Join(workspace, ".git")
	if err := os.WriteFile(pointer, []byte("gitdir: /original\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := runDarwinSandboxTestCommand(t, workspace, strings.Join([]string{
		"echo changed > .git",
		"mv .git moved",
		"rm -f .git",
		"mkdir -p \"$TMPDIR/fake/.git\"",
		"mv \"$PWD\" \"$TMPDIR/away\" && mv \"$TMPDIR/fake\" \"$PWD\"",
		"echo fine > ordinary.txt",
	}, "\n"))
	if result.Error != nil || result.ExitCode != 0 {
		t.Fatalf("ordinary write failed: %+v, stderr=%s", result, result.Stderr)
	}
	if data, err := os.ReadFile(pointer); err != nil || string(data) != "gitdir: /original\n" {
		t.Fatalf(".git was replaced: %q, %v", data, err)
	}
}
