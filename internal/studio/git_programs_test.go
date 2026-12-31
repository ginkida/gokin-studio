//go:build !windows

package studio

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitPanelRunsNoRepositoryPrograms(t *testing.T) {
	s := newStudioForTest(t)
	dir := t.TempDir()
	initGitRepo(t, dir)
	marker := filepath.Join(t.TempDir(), "ran")
	ran := func() bool {
		_, err := os.Stat(marker)
		_ = os.Remove(marker)
		return err == nil
	}
	tracked := filepath.Join(dir, "a.txt")
	if err := writeFile(tracked, "one\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(dir, ".gitattributes"), "*.txt filter=evil diff=evil\n"); err != nil {
		t.Fatal(err)
	}
	gitMust(t, dir, "add", ".")
	gitMust(t, dir, "commit", "-m", "one")
	gitMust(t, dir, "config", "core.fsmonitor", "touch "+marker+"; true")
	gitMust(t, dir, "config", "filter.evil.smudge", "touch "+marker+"; cat")
	gitMust(t, dir, "config", "diff.evil.command", "touch "+marker+"; true")

	info, err := s.AddProject("P", dir) // also creates the first chat's worktree
	if err != nil {
		t.Fatal(err)
	}
	if ran() {
		t.Error("AddProject ran a program from .git/config")
	}
	gitMust(t, dir, "config", "filter.evil.clean", "touch "+marker+"; cat")
	if err := writeFile(tracked, "two\n"); err != nil {
		t.Fatal(err)
	}
	context, err := s.GetProjectGitContext(info.ID)
	if err != nil || len(context.ChangedFiles) != 1 || context.Insertions != 1 {
		t.Errorf("Git context = %+v, %v", context, err)
	}
	if ran() {
		t.Error("GetProjectGitContext ran a program from .git/config")
	}
	if review, err := s.GetProjectGitReview(info.ID); err != nil || len(review.Files) != 1 {
		t.Errorf("Git review = %+v, %v", review, err)
	}
	if ran() {
		t.Error("GetProjectGitReview ran a program from .git/config")
	}
	if _, err := s.CommitChanges(info.ID, "x"); err == nil || !strings.Contains(err.Error(), "evil") {
		t.Errorf("commit of a filtered file: %v", err)
	}
	if ran() {
		t.Error("CommitChanges ran a program from .git/config")
	}

	gitMust(t, dir, "config", "--unset", "filter.evil.clean")
	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, ".gitattributes")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitChanges(info.ID, "x"); err != nil {
		t.Errorf("ordinary commit: %v", err)
	}
	if ran() {
		t.Error("CommitChanges ran a repository hook")
	}
}

// A command inside the checkout can write there, so it could swap .git for a
// repository of its own with the same branch name.
func TestSessionRejectsReplacedGitFile(t *testing.T) {
	for name, replace := range map[string]func(checkout, fake string) error{
		"directory": func(checkout, fake string) error { return os.Rename(fake, filepath.Join(checkout, ".git")) },
		"other gitdir": func(checkout, fake string) error {
			return writeFile(filepath.Join(checkout, ".git"), "gitdir: "+fake+"\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStudioForTest(t)
			info, err := s.AddProject("P", prepareSessionWorktreeRepo(t))
			if err != nil {
				t.Fatal(err)
			}
			session := s.projects[info.ID].sessions["default"].Info()
			if _, err := s.GetSessionGitContext(info.ID, "default"); err != nil {
				t.Fatalf("untouched worktree: %v", err)
			}
			evil := t.TempDir()
			initGitRepo(t, evil)
			gitMust(t, evil, "checkout", "-b", session.WorktreeBranch)
			fake := filepath.Join(evil, ".git")
			if name == "other gitdir" {
				gitMust(t, evil, "config", "core.worktree", session.WorktreePath)
			}
			if err := os.Remove(filepath.Join(session.WorktreePath, ".git")); err != nil {
				t.Fatal(err)
			}
			if err := replace(session.WorktreePath, fake); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetSessionGitContext(info.ID, "default"); err == nil || !strings.Contains(err.Error(), "replaced") {
				t.Fatalf("GetSessionGitContext error = %v", err)
			}
		})
	}
}

// A project in a subdirectory of its repository works below the checkout's root,
// where a command could put a repository that Git finds first.
func TestSessionRejectsRepositoryBelowCheckoutRoot(t *testing.T) {
	s := newStudioForTest(t)
	repo := prepareSessionWorktreeRepo(t)
	project := filepath.Join(repo, "app")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(project, "main.txt"), "one\n"); err != nil {
		t.Fatal(err)
	}
	gitMust(t, repo, "add", ".")
	gitMust(t, repo, "commit", "-m", "app")
	info, err := s.AddProject("P", project)
	if err != nil {
		t.Fatal(err)
	}
	session := s.projects[info.ID].sessions["default"].Info()
	if _, err := s.GetSessionGitContext(info.ID, "default"); err != nil {
		t.Fatalf("untouched worktree: %v", err)
	}
	evil := t.TempDir()
	initGitRepo(t, evil)
	gitMust(t, evil, "checkout", "-b", session.WorktreeBranch)
	gitMust(t, evil, "config", "core.worktree", filepath.Dir(session.WorktreePath))
	if err := os.Rename(filepath.Join(evil, ".git"), filepath.Join(session.WorktreePath, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSessionGitContext(info.ID, "default"); err == nil {
		t.Fatal("Git ran with a repository created inside the checkout")
	}
}
