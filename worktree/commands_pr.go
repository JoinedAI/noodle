package worktree

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// PROpts configures how LandPR pushes a worktree branch and creates/updates a GitHub PR.
type PROpts struct {
	OrderID     string
	Title       string
	Body        string
	Base        string // target base branch name on the remote (e.g. "main")
	AutoMerge   bool   // merge the PR on GitHub immediately after opening (auto + pr mode)
	MergeMethod string // "rebase" (default), "squash", or "merge"
}

// baseRef returns the git ref used for creating worktrees and counting unmerged commits.
func (a *App) baseRef() string {
	if strings.TrimSpace(a.BaseRef) != "" {
		return strings.TrimSpace(a.BaseRef)
	}
	return a.integrationBranch()
}

func (a *App) remoteName() string {
	if strings.TrimSpace(a.Remote) != "" {
		return strings.TrimSpace(a.Remote)
	}
	return "origin"
}

func (a *App) prBranchPrefix() string {
	if strings.TrimSpace(a.PRBranchPrefix) != "" {
		return strings.TrimSpace(a.PRBranchPrefix)
	}
	return "noodle/"
}

// fetchBaseRef fetches a remote tracking base ref (e.g. "origin/main") best-effort.
func (a *App) fetchBaseRef(ref string) {
	ref = strings.TrimSpace(ref)
	remote, branch, ok := strings.Cut(ref, "/")
	if !ok || remote == "" || branch == "" {
		return
	}
	_ = a.git("fetch", remote, branch, "--quiet").Run()
}

// LandPR rebases the worktree onto the latest remote base branch, pushes to a
// remote PR branch, creates or updates a GitHub pull request, and cleans up
// the local worktree and branch without touching the primary checkout.
func (a *App) LandPR(name string, opts PROpts) (string, error) {
	wtPath := WorktreePath(a.Root, name)
	mergeBranch := a.resolveBranchName(name)
	if err := a.acquireMergeLock(); err != nil {
		return "", err
	}
	defer a.releaseMergeLock()

	if _, err := os.Stat(wtPath); os.IsNotExist(err) {
		return "", fmt.Errorf("worktree '%s' does not exist at %s", name, wtPath)
	}
	if err := a.assertCWDSafe(name); err != nil {
		return "", err
	}

	commits := a.countUnmergedCommits(name)
	if commits == 0 {
		a.info(fmt.Sprintf("No commits on '%s' — nothing to push", name))
		return "", nil
	}

	remote := a.remoteName()
	baseBranch := a.resolvePRBaseBranch(opts.Base, remote)
	remoteBaseRef := remote + "/" + baseBranch
	_ = a.git("fetch", remote, baseBranch, "--quiet").Run()

	rebaseTarget := remoteBaseRef
	if a.git("show-ref", "--verify", "--quiet", "refs/remotes/"+remoteBaseRef).Run() != nil {
		rebaseTarget = baseBranch
	}

	stashed := false
	unstaged := a.git("-C", wtPath, "diff", "--quiet").Run() != nil
	staged := a.git("-C", wtPath, "diff", "--cached", "--quiet").Run() != nil
	if unstaged || staged {
		if a.git("-C", wtPath, "stash", "--include-untracked", "--quiet").Run() == nil {
			stashed = true
		}
	}

	a.info(fmt.Sprintf("Rebasing %s onto %s...", name, rebaseTarget))
	if err := a.git("-C", wtPath, "rebase", rebaseTarget).Run(); err != nil {
		if stashed {
			_ = a.git("-C", wtPath, "rebase", "--abort").Run()
			_ = a.git("-C", wtPath, "stash", "pop", "--quiet").Run()
		}
		if a.hasMergeConflicts(wtPath) {
			return "", &MergeConflictError{Branch: mergeBranch, Err: err}
		}
		return "", fmt.Errorf("rebase onto %s failed: %w", rebaseTarget, err)
	}
	if stashed {
		_ = a.git("-C", wtPath, "stash", "pop", "--quiet").Run()
	}

	branchSlug := sanitizePRBranchSlug(opts.OrderID)
	if branchSlug == "" {
		branchSlug = sanitizePRBranchSlug(mergeBranch)
	}
	remoteBranch := a.prBranchPrefix() + branchSlug

	// Fetch existing remote branch if present so --force-with-lease tracks retries cleanly.
	_ = a.git("-C", wtPath, "fetch", remote, remoteBranch, "--quiet").Run()
	if err := a.gitRunWithDetails("-C", wtPath, "push", "--force-with-lease", "-u", remote, "HEAD:refs/heads/"+remoteBranch); err != nil {
		return "", fmt.Errorf("push %s to %s/%s: %w", name, remote, remoteBranch, err)
	}

	title := strings.TrimSpace(opts.Title)
	if title == "" {
		if subj, err := a.gitOutput("-C", wtPath, "log", "-1", "--format=%s"); err == nil && subj != "" {
			title = subj
		} else {
			title = remoteBranch
		}
	}
	body := strings.TrimSpace(opts.Body)

	creator := a.PRCreator
	if creator == nil {
		creator = defaultGHPRCreator
	}
	prURL, err := creator(a.Root, baseBranch, remoteBranch, title, body)
	if err != nil {
		return "", fmt.Errorf("create PR for %s: %w", remoteBranch, err)
	}
	prURL = extractPRURL(prURL)

	if opts.AutoMerge && prURL != "" {
		method := strings.ToLower(strings.TrimSpace(opts.MergeMethod))
		if method == "" {
			method = "rebase"
		}
		merger := a.PRMerger
		if merger == nil {
			merger = defaultGHPRMerger
		}
		if err := merger(a.Root, prURL, method); err != nil {
			return prURL, fmt.Errorf("auto-merge PR %s: %w", prURL, err)
		}
	}

	warnings := a.cleanupWorktreeAndBranch(wtPath, mergeBranch, true)
	if err := a.runPRPostMergeHook(name, prURL); err != nil {
		warnings = append(warnings, err.Error())
	}
	for _, warning := range warnings {
		a.warnf("WARNING: %s\n", warning)
	}

	a.printf("\nDone. %s pushed to %s and PR opened: %s\n", name, remoteBranch, prURL)
	return prURL, nil
}

func (a *App) resolvePRBaseBranch(override, remote string) string {
	candidate := strings.TrimSpace(override)
	if candidate == "" {
		candidate = strings.TrimSpace(a.BaseRef)
	}
	if candidate == "" {
		return a.integrationBranch()
	}
	candidate = strings.TrimPrefix(candidate, remote+"/")
	candidate = strings.TrimPrefix(candidate, "refs/heads/")
	candidate = strings.TrimPrefix(candidate, "refs/remotes/"+remote+"/")
	if candidate == "" {
		return a.integrationBranch()
	}
	return candidate
}

func sanitizePRBranchSlug(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	var b strings.Builder
	lastDash := false
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-.")
}

func extractPRURL(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "https://") || strings.HasPrefix(trimmed, "http://") {
			fields := strings.Fields(trimmed)
			if len(fields) > 0 {
				return fields[0]
			}
		}
	}
	return strings.TrimSpace(raw)
}

func defaultGHPRCreator(root, base, head, title, body string) (string, error) {
	listCmd := exec.Command("gh", "pr", "list", "--head", head, "--state", "open", "--json", "url", "--jq", ".[0].url")
	listCmd.Dir = root
	if out, err := listCmd.Output(); err == nil {
		if existing := extractPRURL(string(out)); existing != "" {
			editCmd := exec.Command("gh", "pr", "edit", existing, "--title", title, "--body", body)
			editCmd.Dir = root
			_ = editCmd.Run()
			return existing, nil
		}
	}

	createCmd := exec.Command("gh", "pr", "create", "--base", base, "--head", head, "--title", title, "--body", body)
	createCmd.Dir = root
	var stderr strings.Builder
	createCmd.Stderr = &stderr
	out, err := createCmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(string(out))
		}
		return "", fmt.Errorf("gh pr create: %w: %s", err, detail)
	}
	return extractPRURL(string(out)), nil
}

func defaultGHPRMerger(root, prURL, method string) error {
	flag := "--rebase"
	switch method {
	case "squash":
		flag = "--squash"
	case "merge":
		flag = "--merge"
	}
	mergeCmd := exec.Command("gh", "pr", "merge", prURL, flag, "--delete-branch")
	mergeCmd.Dir = root
	out, err := mergeCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("gh pr merge %s: %w: %s", prURL, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (a *App) runPRPostMergeHook(wtName, prURL string) error {
	command := strings.TrimSpace(a.PostMerge)
	if command == "" {
		return nil
	}
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = a.Root
	cmd.Env = append(os.Environ(),
		"NOODLE_WORKTREE_NAME="+wtName,
		"NOODLE_WORKTREE_PATH="+a.Root,
		"NOODLE_WORKTREE_ROOT="+a.Root,
		"NOODLE_PR_URL="+prURL,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		details := strings.TrimSpace(string(out))
		if details == "" {
			return fmt.Errorf("worktree post_merge hook failed: %w", err)
		}
		return fmt.Errorf("worktree post_merge hook failed: %w: %s", err, details)
	}
	return nil
}
