package loop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/poteto/noodle/adapter"
)

// detectBacklogChange compares the meaningful backlog state against the last
// observed cycle and returns (true, summary) whenever items are added, removed,
// or updated (title, status, state, priority, plan, labels). The first cycle
// seeds the baseline without firing a spurious wakeup.
func (l *Loop) detectBacklogChange(items []adapter.BacklogItem) (bool, string) {
	curr := make(map[string]string, len(items))
	titles := make(map[string]string, len(items))
	ids := make([]string, 0, len(items))
	for _, item := range items {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		curr[id] = backlogItemSignature(item)
		titles[id] = strings.TrimSpace(item.Title)
		ids = append(ids, id)
	}
	sort.Strings(ids)
	h := sha256.New()
	for _, id := range ids {
		_, _ = fmt.Fprintf(h, "%s=%s\n", id, curr[id])
	}
	fp := hex.EncodeToString(h.Sum(nil))

	if l.lastBacklogItems == nil {
		l.lastBacklogItems = curr
		l.lastBacklogFingerprint = fp
		return false, ""
	}
	if fp == l.lastBacklogFingerprint {
		return false, ""
	}

	var added, updated, removed []string
	for _, id := range ids {
		prevSig, existed := l.lastBacklogItems[id]
		if !existed {
			added = append(added, fmt.Sprintf("%s (%s)", id, titles[id]))
		} else if prevSig != curr[id] {
			updated = append(updated, id)
		}
	}
	for id := range l.lastBacklogItems {
		if _, exists := curr[id]; !exists {
			removed = append(removed, id)
		}
	}
	sort.Strings(removed)

	l.lastBacklogItems = curr
	l.lastBacklogFingerprint = fp

	var parts []string
	if len(added) > 0 {
		parts = append(parts, "added: "+strings.Join(added, ", "))
	}
	if len(updated) > 0 {
		parts = append(parts, "updated: "+strings.Join(updated, ", "))
	}
	if len(removed) > 0 {
		parts = append(parts, "removed: "+strings.Join(removed, ", "))
	}
	return true, strings.Join(parts, "; ")
}

func backlogItemSignature(item adapter.BacklogItem) string {
	stateVal := ""
	priorityVal := ""
	labelsVal := ""
	if item.Extra != nil {
		if v, ok := item.Extra["state"]; ok && v != nil {
			stateVal = fmt.Sprint(v)
		}
		if v, ok := item.Extra["priority"]; ok && v != nil {
			priorityVal = fmt.Sprint(v)
		}
		if v, ok := item.Extra["labels"]; ok && v != nil {
			labelsVal = fmt.Sprint(v)
		}
	}
	return strings.Join([]string{
		strings.TrimSpace(item.Title),
		strings.TrimSpace(item.Status),
		strings.TrimSpace(item.Plan),
		strings.TrimSpace(stateVal),
		strings.TrimSpace(priorityVal),
		strings.TrimSpace(labelsVal),
	}, "|")
}

// notifySchedulerBacklogChanged wakes an active steerable scheduler when new
// or modified backlog items appear in mise.json.
func (l *Loop) notifySchedulerBacklogChanged(summary string) {
	msg := fmt.Sprintf("[backlog_changed] Backlog updated (%s). Re-read .noodle/mise.json and write .noodle/orders-next.json if independent non-overlapping work can be scheduled within resources.available.", summary)
	l.logger.Info("backlog changed, waking active scheduler", "summary", summary)
	l.wakeActiveScheduler("backlog change", msg)
}

func (l *Loop) wakeActiveScheduler(reason, msg string) {
	var schedulerCook *cookHandle
	for _, c := range l.cooks.activeCooksByOrder {
		if isScheduleStage(c.stage) {
			schedulerCook = c
			break
		}
	}
	if schedulerCook == nil || schedulerCook.session == nil {
		return
	}
	controller := schedulerCook.session.Controller()
	if !controller.Steerable() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := controller.SendMessage(ctx, msg); err != nil {
			l.logger.Warn("failed to wake scheduler", "reason", reason, "err", err)
		}
	}()
}

// reconcileBaseBranch polls the remote base branch tip SHA (throttled every 30s)
// so external merges to origin/main (non-Noodle PRs) fetch the tracking ref and
// wake the active steerable scheduler to unblock held orders.
func (l *Loop) reconcileBaseBranch(ctx context.Context) {
	remote, branch, ok := l.trackedRemoteBaseBranch()
	if !ok {
		return
	}
	now := l.deps.Now()
	if !l.lastBaseRefCheck.IsZero() && now.Sub(l.lastBaseRefCheck) < prReconcileInterval {
		return
	}
	l.lastBaseRefCheck = now

	resolver := l.TestBaseRefResolver
	if resolver == nil {
		resolver = defaultRemoteBaseRefSHA
	}
	resolveCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	sha, err := resolver(resolveCtx, l.projectDir, remote, branch)
	cancel()
	sha = strings.TrimSpace(sha)
	if err != nil || sha == "" {
		if err != nil {
			l.logger.Debug("base branch poll failed", "remote", remote, "branch", branch, "err", err)
		}
		return
	}
	if l.lastBaseRefSHA == "" {
		l.lastBaseRefSHA = sha
		return
	}
	if sha == l.lastBaseRefSHA {
		return
	}
	prev := l.lastBaseRefSHA
	l.lastBaseRefSHA = sha

	fetcher := l.TestBaseRefFetcher
	if fetcher == nil {
		fetcher = defaultFetchRemoteBranch
	}
	fetchCtx, fetchCancel := context.WithTimeout(ctx, 15*time.Second)
	if err := fetcher(fetchCtx, l.projectDir, remote, branch); err != nil {
		l.logger.Debug("base branch fetch failed", "remote", remote, "branch", branch, "err", err)
	}
	fetchCancel()

	ref := remote + "/" + branch
	l.logger.Info("remote base branch advanced, waking active scheduler",
		"ref", ref,
		"from", shortSHA(prev),
		"to", shortSHA(sha),
	)
	msg := fmt.Sprintf("[main_advanced] Remote base branch %s advanced (%s -> %s). Re-check open GitHub PRs and .noodle/mise.json to dispatch any newly unblocked non-overlapping work.", ref, shortSHA(prev), shortSHA(sha))
	l.wakeActiveScheduler("base branch advanced", msg)
}

func (l *Loop) trackedRemoteBaseBranch() (remote, branch string, ok bool) {
	base := strings.TrimSpace(l.config.Worktree.Base)
	if base != "" {
		if r, b, found := strings.Cut(base, "/"); found && r != "" && b != "" {
			return r, b, true
		}
	}
	if l.config.Worktree.IsPRLanding() {
		r := strings.TrimSpace(l.config.Worktree.Remote)
		if r == "" {
			r = "origin"
		}
		return r, "main", true
	}
	return "", "", false
}

func defaultRemoteBaseRefSHA(ctx context.Context, projectDir, remote, branch string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--heads", remote, "refs/heads/"+branch)
	cmd.Dir = projectDir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}

func defaultFetchRemoteBranch(ctx context.Context, projectDir, remote, branch string) error {
	cmd := exec.CommandContext(ctx, "git", "fetch", "--quiet", remote, branch)
	cmd.Dir = projectDir
	return cmd.Run()
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
