package worktree

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// DiffResult holds the unified diff and diffstat for a worktree branch.
type DiffResult struct {
	Diff string `json:"diff"`
	Stat string `json:"stat"`
}

// DiffWorktree computes the diff between the worktree's branch HEAD and the
// base branch (auto-discovered from origin/HEAD, falling back to "main").
func DiffWorktree(worktreePath string) (DiffResult, error) {
	if _, err := os.Stat(worktreePath); err != nil {
		return DiffResult{}, fmt.Errorf("worktree path not found: %s", worktreePath)
	}

	absPath, err := filepath.Abs(worktreePath)
	if err != nil {
		return DiffResult{}, fmt.Errorf("resolve absolute path: %w", err)
	}

	base := discoverBaseBranch(absPath)

	diff, err := gitOutput(absPath, "diff", "--no-ext-diff", "--no-textconv", base+"...HEAD")
	if err != nil {
		return DiffResult{}, fmt.Errorf("git diff: %w", err)
	}

	stat, err := gitOutput(absPath, "diff", "--no-ext-diff", "--no-textconv", "--stat", base+"...HEAD")
	if err != nil {
		return DiffResult{}, fmt.Errorf("git diff --stat: %w", err)
	}

	return DiffResult{Diff: diff, Stat: stat}, nil
}

type ghPRFileStat struct {
	Path      string `json:"path"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

// DiffPR fetches the unified diff and file summary for an open pull request via gh CLI.
func DiffPR(repoRoot, prURL string) (DiffResult, error) {
	prURL = strings.TrimSpace(prURL)
	if prURL == "" {
		return DiffResult{}, fmt.Errorf("pull request URL empty")
	}
	diffCmd := exec.Command("gh", "pr", "diff", prURL)
	diffCmd.Dir = repoRoot
	var stderr strings.Builder
	diffCmd.Stderr = &stderr
	diffOut, err := diffCmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(string(diffOut))
		}
		return DiffResult{}, fmt.Errorf("gh pr diff: %w: %s", err, detail)
	}

	var stat string
	filesCmd := exec.Command("gh", "pr", "view", prURL, "--json", "files")
	filesCmd.Dir = repoRoot
	if filesOut, filesErr := filesCmd.Output(); filesErr == nil {
		var payload struct {
			Files []ghPRFileStat `json:"files"`
		}
		if json.Unmarshal(filesOut, &payload) == nil && len(payload.Files) > 0 {
			stat = formatPRFileStat(payload.Files)
		}
	}

	return DiffResult{
		Diff: strings.TrimSpace(string(diffOut)),
		Stat: stat,
	}, nil
}

func formatPRFileStat(files []ghPRFileStat) string {
	maxPath := 0
	totalAdd, totalDel := 0, 0
	for _, f := range files {
		if len(f.Path) > maxPath {
			maxPath = len(f.Path)
		}
		totalAdd += f.Additions
		totalDel += f.Deletions
	}
	var b strings.Builder
	for _, f := range files {
		changes := f.Additions + f.Deletions
		fmt.Fprintf(&b, " %-*s | %d +%d/-%d\n", maxPath, f.Path, changes, f.Additions, f.Deletions)
	}
	fileWord := "files"
	if len(files) == 1 {
		fileWord = "file"
	}
	fmt.Fprintf(&b, " %d %s changed, %d insertions(+), %d deletions(-)", len(files), fileWord, totalAdd, totalDel)
	return b.String()
}

// discoverBaseBranch returns the default branch name from origin/HEAD,
// falling back to "main" on any error.
func discoverBaseBranch(repoPath string) string {
	ref, err := gitOutput(repoPath, "symbolic-ref", "refs/remotes/origin/HEAD")
	if err != nil {
		return "main"
	}
	// ref looks like "refs/remotes/origin/main" — extract branch name.
	if name := strings.TrimPrefix(ref, "refs/remotes/origin/"); name != ref {
		// Guard against ref names starting with "-" which git would
		// interpret as option flags.
		if strings.HasPrefix(name, "-") {
			return "main"
		}
		return name
	}
	return "main"
}

func gitOutput(repoPath string, args ...string) (string, error) {
	full := append([]string{"-C", repoPath}, args...)
	cmd := exec.Command("git", full...)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
