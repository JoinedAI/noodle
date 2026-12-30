package loop

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/poteto/noodle/internal/ingest"
	"github.com/poteto/noodle/internal/state"
	"github.com/poteto/noodle/worktree"
)

func isQualityStage(taskKey, skill string) bool {
	return strings.EqualFold(strings.TrimSpace(taskKey), "quality") ||
		strings.EqualFold(strings.TrimSpace(skill), "quality")
}

func isPlanStage(taskKey, skill string) bool {
	return strings.EqualFold(strings.TrimSpace(taskKey), "plan") ||
		strings.EqualFold(strings.TrimSpace(skill), "plan")
}

func isPlanOnlyOrder(order state.OrderNode) bool {
	if len(order.Stages) == 0 {
		return false
	}
	for _, stage := range order.Stages {
		if !isPlanStage(stage.TaskKey, stage.Skill) {
			return false
		}
	}
	return true
}

// shouldCloseBacklogOnComplete reports whether completing orderID should fire
// the backlog "done" adapter. Plan-only orders only land a specification and
// leave implementation pending, so the ticket must stay open.
func (l *Loop) shouldCloseBacklogOnComplete(orderID string) bool {
	order, ok := l.canonical.Orders[orderID]
	if ok && isPlanOnlyOrder(order) {
		l.logger.Info("skipping backlog done for plan-only order", "order", orderID)
		return false
	}
	return true
}

// hasNextQualityStage reports whether the immediately following stage in the
// same order is a pending quality review stage.
func (l *Loop) hasNextQualityStage(orderID string, stageIndex int) bool {
	_ = l.ensureCanonicalOrderFromOrders(orderID)
	order, ok := l.canonical.Orders[orderID]
	nextIdx := stageIndex + 1
	if !ok || nextIdx < 0 || nextIdx >= len(order.Stages) {
		return false
	}
	next := order.Stages[nextIdx]
	return next.Status == state.StagePending && isQualityStage(next.TaskKey, next.Skill)
}

// deferMergeForQuality completes a stage with unmerged commits without merging,
// parking, or deleting its worktree so the following quality stage can inspect
// the unmerged branch before anything lands on main.
func (l *Loop) deferMergeForQuality(ctx context.Context, cook *cookHandle, msg *string) error {
	l.logger.Info("deferring merge for quality review",
		"order", cook.orderID, "stage", cook.stageIndex, "worktree", cook.worktreeName)
	if err := l.emitEventChecked(ingest.EventStageCompleted, l.mergeLifecyclePayload(cook, false)); err != nil {
		return err
	}
	return l.advanceAndPersist(ctx, cook, msg)
}

// completeWithoutMerge handles a successful non-mergeable stage (e.g. standalone
// review or zero-diff stage) by advancing and cleaning up its empty worktree.
func (l *Loop) completeWithoutMerge(ctx context.Context, cook *cookHandle, msg *string) error {
	if err := l.advanceAndPersist(ctx, cook, msg); err != nil {
		return err
	}
	l.cleanupCookWorktree(cook)
	return nil
}

// handoffWorktreeForQuality returns the unmerged worktree name from the
// immediately preceding stage so a quality stage reviews that exact branch.
func (l *Loop) handoffWorktreeForQuality(orderID string, stageIndex int) string {
	if stageIndex <= 0 {
		return ""
	}
	_ = l.ensureCanonicalOrderFromOrders(orderID)
	order, ok := l.canonical.Orders[orderID]
	if !ok || stageIndex-1 >= len(order.Stages) {
		return ""
	}
	prev := order.Stages[stageIndex-1]
	wtName := ""
	for i := len(prev.Attempts) - 1; i >= 0; i-- {
		if candidate := strings.TrimSpace(prev.Attempts[i].WorktreeName); candidate != "" {
			wtName = candidate
			break
		}
	}
	if wtName == "" {
		wtName = cookBaseName(orderID, stageIndex-1, prev.TaskKey)
	}
	if wtName == "" {
		return ""
	}
	hasChanges, err := l.deps.Worktree.HasUnmergedCommits(wtName)
	if err != nil || !hasChanges {
		return ""
	}
	return wtName
}

// qualityHandoffContext builds prompt context when a quality stage runs inside
// a handed-off unmerged execution worktree.
func qualityHandoffContext(worktreePath, name string) string {
	out, err := exec.Command("git", "-C", worktreePath, "log", "main..HEAD", "--oneline").Output()
	if err != nil {
		return ""
	}
	lines := strings.TrimSpace(string(out))
	if lines == "" {
		return ""
	}
	commits := strings.Split(lines, "\n")
	return fmt.Sprintf(
		"You are reviewing the unmerged execution worktree %q (%d commit(s) ahead of main):\n%s\n\nInspect `git diff main..HEAD` directly. Do not commit code changes on this branch.",
		name, len(commits), lines,
	)
}

// refreshStaleCleanWorktree recreates a reused worktree/branch at current main
// when it has zero unmerged commits, a clean working tree, and sits behind main.
func (l *Loop) refreshStaleCleanWorktree(name string) (bool, error) {
	hasUnmerged, err := l.deps.Worktree.HasUnmergedCommits(name)
	if err != nil || hasUnmerged {
		return false, nil
	}
	wtPath := l.worktreePath(name)
	statusOut, err := exec.Command("git", "-C", wtPath, "status", "--porcelain").Output()
	if err != nil || strings.TrimSpace(string(statusOut)) != "" {
		return false, nil
	}
	behindOut, err := exec.Command("git", "-C", wtPath, "rev-list", "--count", "HEAD..main").Output()
	if err != nil {
		return false, nil
	}
	behind, err := strconv.Atoi(strings.TrimSpace(string(behindOut)))
	if err != nil || behind <= 0 {
		return false, nil
	}
	if err := l.deps.Worktree.Cleanup(name, worktree.CleanupOpts{Force: true}); err != nil {
		return false, err
	}
	if err := l.deps.Worktree.Create(name); err != nil {
		return false, err
	}
	l.logger.Info("refreshed stale clean worktree to main", "worktree", name, "commits_behind", behind)
	return true, nil
}
