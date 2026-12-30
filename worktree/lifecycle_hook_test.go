package worktree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreePostCreateAndPostMergeHooks(t *testing.T) {
	root := t.TempDir()
	if err := runGitFixture(root, "init", "-q"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if err := runGitFixture(root, "config", "user.email", "test@test.com"); err != nil {
		t.Fatalf("git config email: %v", err)
	}
	if err := runGitFixture(root, "config", "user.name", "Test"); err != nil {
		t.Fatalf("git config name: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "Cargo.toml"), []byte("[workspace]\n"), 0o644); err != nil {
		t.Fatalf("write Cargo.toml: %v", err)
	}
	if err := runGitFixture(root, "add", "."); err != nil {
		t.Fatalf("git add: %v", err)
	}
	if err := runGitFixture(root, "commit", "-m", "initial"); err != nil {
		t.Fatalf("git commit: %v", err)
	}
	if err := runGitFixture(root, "branch", "-M", "main"); err != nil {
		t.Fatalf("git branch: %v", err)
	}

	hookLog := filepath.Join(root, ".hook-log.txt")
	app := &App{
		Root:           root,
		Quiet:          true,
		SkipDepInstall: true,
		PostCreate:     `printf 'create:%s:%s\n' "$NOODLE_WORKTREE_NAME" "$NOODLE_WORKTREE_PATH" >> "` + hookLog + `"`,
		PostMerge:      `printf 'merge:%s\n' "$NOODLE_WORKTREE_NAME" >> "` + hookLog + `"`,
	}

	if err := app.Create("hook-test"); err != nil {
		t.Fatalf("Create: %v", err)
	}

	wtPath := WorktreePath(root, "hook-test")
	if err := os.WriteFile(filepath.Join(wtPath, "hello.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write hello.txt: %v", err)
	}
	if err := runGitFixture(wtPath, "add", "hello.txt"); err != nil {
		t.Fatalf("git add in worktree: %v", err)
	}
	if err := runGitFixture(wtPath, "commit", "-m", "add hello"); err != nil {
		t.Fatalf("git commit in worktree: %v", err)
	}

	if err := app.Merge("hook-test"); err != nil {
		t.Fatalf("Merge: %v", err)
	}

	data, err := os.ReadFile(hookLog)
	if err != nil {
		t.Fatalf("read hook log: %v", err)
	}
	text := string(data)
	if !strings.Contains(text, "create:hook-test:"+wtPath) {
		t.Fatalf("missing create hook line in %q", text)
	}
	if !strings.Contains(text, "merge:hook-test") {
		t.Fatalf("missing merge hook line in %q", text)
	}
}
