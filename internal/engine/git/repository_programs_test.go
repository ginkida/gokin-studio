//go:build !windows

package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type programFixture struct {
	*testing.T
	repo, marker string
}

// newProgramFixture creates a repository with one commit and no user or system
// Git configuration. Programs in the tests leave the marker when they run.
func newProgramFixture(t *testing.T) *programFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	f := &programFixture{t, filepath.Join(t.TempDir(), "repo"), filepath.Join(t.TempDir(), "ran")}
	f.init(f.repo)
	return f
}

func (f *programFixture) init(dir string) {
	f.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.Fatal(err)
	}
	f.git(dir, "init", "-q")
	f.git(dir, "config", "user.name", "t")
	f.git(dir, "config", "user.email", "t@example.invalid")
	f.write(filepath.Join(dir, ".gitattributes"), "*.txt filter=evil diff=evil merge=evil\n")
	f.write(filepath.Join(dir, "a.txt"), "one\n")
	f.git(dir, "add", ".")
	f.git(dir, "commit", "-qm", "one")
}

// git runs plain Git: the fixture is built and controlled with it.
func (f *programFixture) git(dir string, args ...string) {
	f.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		f.Fatalf("git %q: %v\n%s", args, err, out)
	}
}

func (f *programFixture) write(path, body string) {
	f.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		f.Fatal(err)
	}
}

func (f *programFixture) ran() bool {
	_, err := os.Stat(f.marker)
	_ = os.Remove(f.marker)
	return err == nil
}

func (f *programFixture) safe(args ...string) (string, error) {
	f.Helper()
	out, err := newCommandContext(f.Context(), f.repo, args...).CombinedOutput()
	if f.ran() {
		f.Errorf("git %q ran a program from .git/config", args)
	}
	return string(out), err
}

func (f *programFixture) mustSafe(args ...string) {
	f.Helper()
	if out, err := f.safe(args...); err != nil {
		f.Fatalf("git %q: %v\n%s", args, err, out)
	}
}

// control proves that the fixture is live: plain Git does run the program.
func (f *programFixture) control(args ...string) {
	f.Helper()
	_ = exec.Command("git", append([]string{"-C", f.repo}, args...)...).Run()
	if !f.ran() {
		f.Fatalf("fixture is inert: plain git %q ran nothing", args)
	}
}

func TestReadOnlyGitRunsNoRepositoryPrograms(t *testing.T) {
	f := newProgramFixture(t)
	f.git(f.repo, "config", "filter.evil.clean", "touch "+f.marker+"; cat")
	f.git(f.repo, "config", "filter.evil.required", "true")
	f.git(f.repo, "config", "diff.evil.textconv", "touch "+f.marker+"; cat")
	f.git(f.repo, "config", "diff.evil.command", "touch "+f.marker+"; true")
	f.git(f.repo, "config", "diff.external", "touch "+f.marker+"; true")
	f.git(f.repo, "config", "core.fsmonitor", "touch "+f.marker+"; true")
	f.write(filepath.Join(f.repo, "a.txt"), "two\n") // same size, so Git compares content

	f.control("status")
	f.mustSafe("status", "--porcelain")
	f.mustSafe("diff")
	f.mustSafe("diff", "HEAD", "--numstat")
	f.mustSafe("--literal-pathspecs", "diff", "--", "a.txt")
	f.mustSafe("blame", "a.txt")
	f.mustSafe("log", "-p")
	f.mustSafe("show", "HEAD")
	f.mustSafe("stash", "list")
}

// Git runs `git status` inside every submodule, where another .git/config rules.
func TestSubmoduleConfigurationRunsNoPrograms(t *testing.T) {
	f := newProgramFixture(t)
	submodule := filepath.Join(f.repo, "sub")
	f.init(submodule)
	f.git(f.repo, "-c", "advice.addEmbeddedRepo=false", "add", "sub")
	f.git(f.repo, "commit", "-qm", "sub")
	f.git(submodule, "config", "filter.evil.clean", "touch "+f.marker+"; cat")
	dirty := func(body string) { f.write(filepath.Join(submodule, "a.txt"), body) }

	dirty("two\n")
	f.control("status")
	f.mustSafe("status", "--porcelain")
	f.mustSafe("diff", "HEAD", "--numstat")
	f.mustSafe("add", "-A")
	f.mustSafe("commit", "--allow-empty", "-m", "x")
	f.mustSafe("checkout", "-q", "-b", "other")
}

// The submodule is unknown to the index until the branch is checked out.
func TestCheckoutOfBranchWithSubmoduleRunsNoPrograms(t *testing.T) {
	f := newProgramFixture(t)
	submodule := filepath.Join(f.repo, "sub")
	f.git(f.repo, "checkout", "-q", "-b", "with-submodule")
	f.init(submodule)
	f.write(filepath.Join(f.repo, ".gitmodules"), "[submodule \"sub\"]\n\tpath = sub\n\turl = x\n\tignore = none\n")
	f.git(f.repo, "-c", "advice.addEmbeddedRepo=false", "add", "sub", ".gitmodules")
	f.git(f.repo, "commit", "-qm", "sub")
	f.git(f.repo, "checkout", "-q", "-")
	f.git(submodule, "config", "filter.evil.clean", "touch "+f.marker+"; cat")
	f.write(filepath.Join(submodule, "a.txt"), "two\n")
	f.mustSafe("checkout", "with-submodule")
	f.git(f.repo, "checkout", "-q", "-f", "-")
	_ = os.Remove(f.marker)
	f.control("checkout", "with-submodule")
}

// diff.submodule=diff makes a plain git diff start another one in the submodule.
func TestSubmoduleDiffRunsNoPrograms(t *testing.T) {
	f := newProgramFixture(t)
	submodule := filepath.Join(f.repo, "sub")
	f.init(submodule)
	f.git(f.repo, "-c", "advice.addEmbeddedRepo=false", "add", "sub")
	f.git(f.repo, "commit", "-qm", "sub")
	f.write(filepath.Join(submodule, "a.txt"), "two\n")
	f.git(submodule, "commit", "-qam", "two")
	f.git(submodule, "config", "diff.external", "touch "+f.marker+"; true")
	f.git(f.repo, "config", "diff.submodule", "diff")
	f.control("diff")
	f.mustSafe("diff")
	f.git(f.repo, "commit", "-qam", "bump")
	f.mustSafe("show", "HEAD")
	f.mustSafe("log", "-p")
}

// An attribute can name the driver "": "*.txt filter=".
func TestUnnamedDriverRunsNoPrograms(t *testing.T) {
	f := newProgramFixture(t)
	f.write(filepath.Join(f.repo, ".gitattributes"), "*.txt filter= merge=\n")
	f.git(f.repo, "config", "filter..clean", "touch "+f.marker+"; cat")
	f.write(filepath.Join(f.repo, "a.txt"), "two\n")
	f.control("status")
	f.mustSafe("status")
	f.mustSafe("diff")
	if out, err := f.safe("add", "a.txt"); err == nil {
		t.Errorf("the file was added without its filter: %s", out)
	}
}

// controlOrSkip is control for settings that only newer Git versions know.
func (f *programFixture) controlOrSkip(args ...string) {
	f.Helper()
	_ = exec.Command("git", append([]string{"-C", f.repo}, args...)...).Run()
	if !f.ran() {
		f.Skip("this Git version does not know the setting")
	}
}

// Since Git 2.54 a hook can be a setting, which core.hooksPath does not affect.
func TestConfiguredHooksDoNotRun(t *testing.T) {
	f := newProgramFixture(t)
	f.git(f.repo, "config", "hook.evil.command", "touch "+f.marker)
	for _, event := range []string{"post-index-change", "pre-commit", "post-checkout", "reference-transaction", "pre-push"} {
		f.git(f.repo, "config", "--add", "hook.evil.event", event)
	}
	_ = os.Remove(f.marker)
	f.controlOrSkip("commit", "--allow-empty", "-m", "x")
	f.write(filepath.Join(f.repo, "a.txt"), "two\n")
	f.mustSafe("status")
	f.mustSafe("add", "-A")
	f.mustSafe("commit", "-m", "x")
	f.mustSafe("checkout", "-q", "-b", "other")
	f.mustSafe("checkout", "-q", "-")
	f.mustSafe("branch", "-D", "other")
	f.mustSafe("worktree", "add", "-q", "--detach", filepath.Join(t.TempDir(), "w"))
	remote := filepath.Join(t.TempDir(), "remote")
	f.git(f.repo, "init", "-q", "--bare", remote)
	f.mustSafe("push", "-q", remote, "HEAD")
}

func TestBranchSortRunsNoSigningProgram(t *testing.T) {
	f := newProgramFixture(t)
	program := filepath.Join(t.TempDir(), "gpg")
	f.write(program, "#!/bin/sh\ntouch "+f.marker+"\n")
	if err := os.Chmod(program, 0o700); err != nil {
		t.Fatal(err)
	}
	commit, err := exec.Command("git", "-C", f.repo, "cat-file", "commit", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	signature := "\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n x\n -----END PGP SIGNATURE-----\n\n"
	hash := exec.Command("git", "-C", f.repo, "hash-object", "-t", "commit", "-w", "--stdin")
	hash.Stdin = strings.NewReader(strings.Replace(string(commit), "\n\n", signature, 1))
	signed, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	f.git(f.repo, "branch", "signed", strings.TrimSpace(string(signed)))
	f.git(f.repo, "config", "gpg.program", program)
	f.git(f.repo, "config", "branch.sort", "signature")
	f.controlOrSkip("branch")
	_, _ = f.safe("branch")
}

// A commit starts git maintenance, which can run gc.recentObjectsHook.
func TestCommitStartsNoMaintenance(t *testing.T) {
	f := newProgramFixture(t)
	f.git(f.repo, "config", "gc.auto", "1")
	f.git(f.repo, "config", "gc.autoDetach", "false")
	f.git(f.repo, "config", "maintenance.autoDetach", "false")
	f.git(f.repo, "config", "maintenance.strategy", "gc")
	for i := range 600 { // enough for Git to find objects/17 crowded
		f.write(filepath.Join(f.repo, "f"+strconv.Itoa(i)), strconv.Itoa(i))
	}
	f.git(f.repo, "add", ".")
	packs := func() int {
		found, _ := filepath.Glob(filepath.Join(f.repo, ".git", "objects", "pack", "*.pack"))
		return len(found)
	}
	f.mustSafe("commit", "-q", "-m", "safe")
	if packs() != 0 {
		t.Error("the commit started maintenance")
	}
	f.git(f.repo, "commit", "-q", "--allow-empty", "-m", "plain")
	if packs() == 0 {
		t.Fatal("fixture is inert: plain git started no maintenance")
	}
}

// A missing object in a promisor repository is fetched on demand, which starts
// the transport command the repository names.
func TestLazyFetchRunsNoTransportCommand(t *testing.T) {
	f := newProgramFixture(t)
	out, err := exec.Command("git", "-C", f.repo, "rev-parse", "HEAD:a.txt").Output()
	if err != nil {
		t.Fatal(err)
	}
	blob := strings.TrimSpace(string(out))
	if err := os.Remove(filepath.Join(f.repo, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(f.repo, "a.txt"), "two\n")
	f.git(f.repo, "config", "core.repositoryformatversion", "1")
	f.git(f.repo, "config", "extensions.partialClone", "origin")
	f.git(f.repo, "config", "remote.origin.promisor", "true")
	f.git(f.repo, "config", "remote.origin.uploadpack", "touch "+f.marker+"; false")
	f.git(f.repo, "config", "core.sshCommand", "touch "+f.marker+"; false")
	f.git(f.repo, "config", "protocol.ext.allow", "always")
	f.git(f.repo, "config", "protocol.file.allow", "always")
	for _, url := range []string{f.repo, "ssh://host.invalid/x", "ext::sh -c touch% " + f.marker} {
		f.git(f.repo, "config", "remote.origin.url", url)
		f.control("diff", "HEAD")
		_, _ = f.safe("diff", "HEAD") // fails: the object really is missing
		_, _ = f.safe("show", "HEAD:a.txt")
	}
}

func TestWritingGitRunsNoRepositoryPrograms(t *testing.T) {
	f := newProgramFixture(t)
	f.git(f.repo, "checkout", "-q", "-b", "side")
	f.write(filepath.Join(f.repo, "a.txt"), "side\n")
	f.git(f.repo, "commit", "-qam", "side")
	f.git(f.repo, "checkout", "-q", "-")
	f.write(filepath.Join(f.repo, "a.txt"), "main\n")
	f.git(f.repo, "commit", "-qam", "main")

	f.git(f.repo, "config", "merge.evil.driver", "touch "+f.marker+"; false")
	f.git(f.repo, "config", "commit.gpgSign", "true")
	f.git(f.repo, "config", "gpg.program", filepath.Join(f.repo, "sign.sh"))
	f.write(filepath.Join(f.repo, "sign.sh"), "#!/bin/sh\ntouch "+f.marker+"\nexit 1\n")
	if err := os.Chmod(filepath.Join(f.repo, "sign.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GNUPGHOME", t.TempDir()) // no key: signing itself must fail
	f.control("commit", "--allow-empty", "-m", "x")
	_, _ = f.safe("commit", "--allow-empty", "-m", "x")
	f.git(f.repo, "config", "commit.gpgSign", "false")

	f.control("merge", "side")
	f.git(f.repo, "merge", "--abort")
	if out, err := f.safe("merge", "side"); err == nil || !strings.Contains(out, "CONFLICT") {
		t.Errorf("merge without its driver: %v\n%s", err, out)
	}
	merged, err := os.ReadFile(filepath.Join(f.repo, "a.txt"))
	if err != nil || !strings.Contains(string(merged), "<<<<<<<") {
		t.Errorf("no ordinary text merge took place: %q, %v", merged, err)
	}
	f.git(f.repo, "merge", "--abort")

	f.git(f.repo, "config", "filter.evil.smudge", "touch "+f.marker+"; cat")
	f.mustSafe("worktree", "add", "-q", filepath.Join(t.TempDir(), "w"), "side")
}

// Dropping the clean filter must not store unfiltered content unnoticed.
func TestAddRefusesFilesWithARepositoryFilter(t *testing.T) {
	f := newProgramFixture(t)
	// An entry as new as the index would be compared again by every command.
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(f.repo, "a.txt"), past, past); err != nil {
		t.Fatal(err)
	}
	f.git(f.repo, "update-index", "--refresh")
	f.git(f.repo, "config", "filter.evil.clean", "touch "+f.marker+"; cat")
	f.write(filepath.Join(f.repo, "other.md"), "plain\n")
	f.mustSafe("add", "other.md")
	f.write(filepath.Join(f.repo, "a.txt"), "changed\n")
	if out, err := f.safe("add", "a.txt"); err == nil || !strings.Contains(out, "evil") {
		t.Errorf("add: %v\n%s", err, out)
	}
}

func TestSafeEnvProtectsGitStartedByOtherPrograms(t *testing.T) {
	f := newProgramFixture(t)
	f.git(f.repo, "config", "filter.evil.clean", "touch "+f.marker+"; cat")
	f.git(f.repo, "config", "core.fsmonitor", "touch "+f.marker+"; true")
	f.write(filepath.Join(f.repo, "a.txt"), "two\n")
	submodule := filepath.Join(f.repo, "sub")
	f.init(submodule)
	f.write(filepath.Join(f.repo, ".gitmodules"), "[submodule \"sub\"]\n\tpath = sub\n\turl = x\n")
	f.git(f.repo, "-c", "advice.addEmbeddedRepo=false", "add", ".gitmodules", "sub")
	f.git(f.repo, "config", "submodule.sub.ignore", "none")
	f.git(submodule, "config", "filter.evil.clean", "touch "+f.marker+"; cat")
	f.write(filepath.Join(submodule, "a.txt"), "two\n")
	_ = os.Remove(f.marker)
	env, err := SafeEnv(t.Context(), f.repo)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", f.repo, "status", "--porcelain")
	cmd.Env = os.Environ()
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if f.ran() {
		t.Error("git started with SafeEnv ran a program from .git/config")
	}
	f.control("status")
}

func TestUserOwnedProgramsSurvive(t *testing.T) {
	record := func(scope, key, value string) string { return scope + "\x00" + key + "\n" + value + "\x00" }
	overrides := func(records ...string) []string {
		t.Helper()
		entries, err := parseProgramSettings([]byte(strings.Join(records, "")))
		if err != nil {
			t.Fatal(err)
		}
		options, err := programOverrides(entries, false)
		if err != nil {
			t.Fatal(err)
		}
		return options
	}
	global := record("global", "filter.lfs.clean", "git-lfs clean -- %f")
	if got := overrides(global); len(got) != 0 {
		t.Errorf("global settings alone were overridden: %q", got)
	}
	if got := overrides(global, record("local", "filter.lfs.clean", "evil")); !slices.Contains(got, "filter.lfs.clean=git-lfs clean -- %f") {
		t.Errorf("the user's filter is lost: %q", got)
	}
	if got := overrides(record("local", "filter.lfs.clean", "git-lfs clean -- %f")); len(got) != 0 {
		t.Errorf("git lfs install --local was overridden: %q", got)
	}
	if got := overrides(record("local", "filter.lfs.smudge", "git-lfs smudge %f")); len(got) != 0 {
		t.Errorf("LFS installed by an older version was disabled: %q", got)
	}

	if got := overrides(global, record("local", "lfs.extension.x.clean", "evil")); !slices.Contains(got, "filter.lfs.clean=") {
		t.Errorf("git-lfs would run the repository's extension: %q", got)
	}
	got := overrides(record("global", "credential.helper", "store"), record("local", "credential.https://h.helper", "!evil"))
	if want := []string{"-c", "credential.helper=", "-c", "credential.helper=store"}; !slices.Equal(got, want) {
		t.Errorf("credential helpers: got %q, want %q", got, want)
	}
}
