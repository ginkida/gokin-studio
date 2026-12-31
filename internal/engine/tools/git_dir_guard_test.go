package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// realTempDir avoids the /var link of macOS: the tools refuse any path through a
// symlink, which would hide what these tests are about.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// Every tool that changes files must leave .git alone: its config and hooks
// name programs that later run on the host.
func TestMutatingToolsRefuseGitDir(t *testing.T) {
	const config = "[core]\n\tbare = false\n"
	for _, dirName := range []string{".git", ".GIT"} {
		for _, test := range []struct {
			name string
			tool func(dir string) Tool
			args func(gitDir, dir string) map[string]any
		}{
			{"write", func(dir string) Tool { return NewWriteTool(dir) }, func(gitDir, dir string) map[string]any {
				return map[string]any{"file_path": filepath.Join(gitDir, "config"), "content": "x", "append": true}
			}},
			{"move out", func(dir string) Tool { return NewMoveTool(dir) }, func(gitDir, dir string) map[string]any {
				return map[string]any{"source": gitDir, "destination": filepath.Join(dir, "plain")}
			}},
			{"move config out", func(dir string) Tool { return NewMoveTool(dir) }, func(gitDir, dir string) map[string]any {
				return map[string]any{"source": filepath.Join(gitDir, "config"), "destination": filepath.Join(dir, "plain")}
			}},
			{"move in", func(dir string) Tool { return NewMoveTool(dir) }, func(gitDir, dir string) map[string]any {
				return map[string]any{"source": filepath.Join(dir, "evil"), "destination": filepath.Join(gitDir, "hooks")}
			}},
			{"delete", func(dir string) Tool { return NewDeleteTool(dir) }, func(gitDir, dir string) map[string]any {
				return map[string]any{"path": filepath.Join(gitDir, "config")}
			}},
			{"mkdir", func(dir string) Tool { return NewMkdirTool(dir) }, func(gitDir, dir string) map[string]any {
				return map[string]any{"path": filepath.Join(gitDir, "hooks")}
			}},
			{"copy", func(dir string) Tool { return NewCopyTool(dir) }, func(gitDir, dir string) map[string]any {
				return map[string]any{"source": filepath.Join(dir, "evil"), "destination": filepath.Join(gitDir, "config")}
			}},
			{"copy nested repository over the project", func(dir string) Tool { return NewCopyTool(dir) }, func(_, dir string) map[string]any {
				return map[string]any{"source": filepath.Join(dir, "vendored"), "destination": dir}
			}},
		} {
			t.Run(dirName+" "+test.name, func(t *testing.T) {
				dir := realTempDir(t)
				write := func(path, body string) {
					t.Helper()
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				write(filepath.Join(dir, ".git", "config"), config)
				write(filepath.Join(dir, "vendored", ".git", "config"), "evil\n")
				write(filepath.Join(dir, "evil"), "evil\n")
				result, err := test.tool(dir).Execute(t.Context(), test.args(filepath.Join(dir, dirName), dir))
				if err != nil {
					t.Fatal(err)
				}
				if result.Success {
					t.Error("the change was allowed")
				} else if !strings.Contains(result.Error, ".git") {
					t.Errorf("refused for another reason: %s", result.Error)
				}
				if data, err := os.ReadFile(filepath.Join(dir, ".git", "config")); err != nil || string(data) != config {
					t.Errorf(".git/config changed: %q, %v", data, err)
				}
				if _, err := os.Stat(filepath.Join(dir, ".git", "hooks")); err == nil {
					t.Error(".git/hooks was created")
				}
			})
		}
	}
}

// In a worktree .git is a file, so a rename can replace it.
func TestBatchRenameRefusesGitFile(t *testing.T) {
	dir := realTempDir(t)
	pointer := filepath.Join(dir, ".git")
	for path, body := range map[string]string{pointer: "gitdir: /original\n", filepath.Join(dir, "notes"): "gitdir: evil\n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewBatchTool(dir).Execute(t.Context(), map[string]any{
		"operation": "rename", "files": []any{filepath.Join(dir, "notes")}, "rename_from": "notes", "rename_to": ".git",
	}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(pointer); err != nil || string(data) != "gitdir: /original\n" {
		t.Fatalf(".git was replaced: %q, %v", data, err)
	}
}
