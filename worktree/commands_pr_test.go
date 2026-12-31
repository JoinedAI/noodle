package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLandPRPushesBranchOpensPRAndLeavesDirtyMainUntouched(t *testing.T) {
	tmp := t.TempDir()
	remoteDir := filepath.Join(tmp, "origin.git")
	repoDir := filepath.Join(tmp, "repo")

	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git -C %s %v failed: %v\n%s", dir, args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	if err := os.MkdirAll(remoteDir, 0o755); err != nil {
		t.Fatalf("mkdir remote: %v", err)
	}
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGit(remoteDir, "init", "--bare", "-b", "main")
	runGit(repoDir, "init", "-b", "main")
	runGit(repoDir, "config", "user.email", "test@example.com")
	runGit(repoDir, "config", "user.name", "Test")
	runGit(repoDir, "remote", "add", "origin", remoteDir)

	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGit(repoDir, "add", "README.md")
	runGit(repoDir, "commit", "-m", "init")
	runGit(repoDir, "push", "-u", "origin", "main")

	// Dirty the primary checkout — PR landing must NOT fail or disturb this edit.
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("local uncommitted edit\n"), 0o644); err != nil {
		t.Fatalf("dirty README: %v", err)
	}

	var gotBase, gotHead, gotTitle, gotBody string
	app := &App{
		Root:           repoDir,
		Quiet:          true,
		SkipDepInstall: true,
		BaseRef:        "origin/main",
		Remote:         "origin",
		PRBranchPrefix: "noodle/",
		PRCreator: func(_, base, head, title, body string) (string, error) {
			gotBase, gotHead, gotTitle, gotBody = base, head, title, body
			return "https://github.com/JoinedAI/app/pull/99", nil
		},
	}

	if err := app.Create("joi-10-0-execute"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	wtPath := WorktreePath(repoDir, "joi-10-0-execute")
	if err := os.WriteFile(filepath.Join(wtPath, "feature.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write feature: %v", err)
	}
	runGit(wtPath, "add", "feature.txt")
	runGit(wtPath, "commit", "-m", "feat: add feature")

	prURL, err := app.LandPR("joi-10-0-execute", PROpts{
		OrderID: "JOI-10",
		Title:   "[JOI-10] Add feature",
		Body:    "Quality passed",
		Base:    "origin/main",
	})
	if err != nil {
		t.Fatalf("LandPR: %v", err)
	}
	if prURL != "https://github.com/JoinedAI/app/pull/99" {
		t.Fatalf("prURL = %q, want PR 99", prURL)
	}
	if gotBase != "main" || gotHead != "noodle/joi-10" || gotTitle != "[JOI-10] Add feature" || gotBody != "Quality passed" {
		t.Fatalf("PRCreator args = (%q, %q, %q, %q)", gotBase, gotHead, gotTitle, gotBody)
	}

	// Remote branch exists on bare origin.
	refs := runGit(remoteDir, "show-ref")
	if !strings.Contains(refs, "refs/heads/noodle/joi-10") {
		t.Fatalf("remote missing refs/heads/noodle/joi-10:\n%s", refs)
	}

	// Local worktree and local branch cleaned up.
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %s removed", wtPath)
	}
	if app.branchExists("joi-10-0-execute") {
		t.Fatal("expected local branch joi-10-0-execute deleted")
	}

	// Primary checkout's dirty edit preserved untouched.
	gotReadme, err := os.ReadFile(filepath.Join(repoDir, "README.md"))
	if err != nil {
		t.Fatalf("read README: %v", err)
	}
	if string(gotReadme) != "local uncommitted edit\n" {
		t.Fatalf("primary checkout README modified: %q", string(gotReadme))
	}
}

func TestExtractPRURLStripsHintFooter(t *testing.T) {
	raw := "https://github.com/JoinedAI/app/pull/1\nhint: if you need to wait for this pull request...\n    gh event listen --resource https://github.com/JoinedAI/app/pull/1\n"
	if got := extractPRURL(raw); got != "https://github.com/JoinedAI/app/pull/1" {
		t.Fatalf("extractPRURL = %q, want clean URL", got)
	}
}

func TestLandPRAutoMergeInvokesMerger(t *testing.T) {
	tmp := t.TempDir()
	remoteDir := filepath.Join(tmp, "origin.git")
	repoDir := filepath.Join(tmp, "repo")
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git -C %s %v failed: %v\n%s", dir, args, err, string(out))
		}
	}
	_ = os.MkdirAll(remoteDir, 0o755)
	_ = os.MkdirAll(repoDir, 0o755)
	runGit(remoteDir, "init", "--bare", "-b", "main")
	runGit(repoDir, "init", "-b", "main")
	runGit(repoDir, "config", "user.email", "test@example.com")
	runGit(repoDir, "config", "user.name", "Test")
	runGit(repoDir, "remote", "add", "origin", remoteDir)
	_ = os.WriteFile(filepath.Join(repoDir, "a.txt"), []byte("v1\n"), 0o644)
	runGit(repoDir, "add", "a.txt")
	runGit(repoDir, "commit", "-m", "init")
	runGit(repoDir, "push", "-u", "origin", "main")

	var mergedURL, mergedMethod string
	app := &App{
		Root:           repoDir,
		Quiet:          true,
		SkipDepInstall: true,
		BaseRef:        "origin/main",
		PRCreator: func(_, _, _, _, _ string) (string, error) {
			return "https://github.com/JoinedAI/app/pull/7\nhint: ignore me\n", nil
		},
		PRMerger: func(_, url, method string) error {
			mergedURL, mergedMethod = url, method
			return nil
		},
	}
	if err := app.Create("joi-11-0-execute"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	wtPath := WorktreePath(repoDir, "joi-11-0-execute")
	_ = os.WriteFile(filepath.Join(wtPath, "b.txt"), []byte("v2\n"), 0o644)
	runGit(wtPath, "add", "b.txt")
	runGit(wtPath, "commit", "-m", "feat: add b")

	url, err := app.LandPR("joi-11-0-execute", PROpts{
		OrderID:   "JOI-11",
		Title:     "[JOI-11] Add b",
		AutoMerge: true,
	})
	if err != nil {
		t.Fatalf("LandPR auto-merge: %v", err)
	}
	if url != "https://github.com/JoinedAI/app/pull/7" {
		t.Fatalf("url = %q, want clean URL", url)
	}
	if mergedURL != "https://github.com/JoinedAI/app/pull/7" || mergedMethod != "rebase" {
		t.Fatalf("PRMerger got (%q, %q), want (pull/7, rebase)", mergedURL, mergedMethod)
	}
}
