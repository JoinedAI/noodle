package loop

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/poteto/noodle/adapter"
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

// shouldCloseBacklogOnComplete reports whether completing cook should fire
// the backlog "done" adapter. Plan-only orders and multi-phase sub-orders only
// land part of a ticket, and PR landing mode only closes Linear once the PR is
// actually merged (auto-merge, UI Merge PR, or external GitHub merge).
func (l *Loop) shouldCloseBacklogOnComplete(cook *cookHandle) bool {
	if cook == nil {
		return false
	}
	orderID := cook.orderID
	order, ok := l.canonical.Orders[orderID]
	if ok && isPlanOnlyOrder(order) {
		l.logger.Info("skipping backlog done for plan-only order", "order", orderID)
		return false
	}
	if _, isSubOrder, hasLinearID := parseLinearOrderID(orderID); hasLinearID && isSubOrder {
		l.logger.Info("skipping backlog done for phased sub-order", "order", orderID)
		return false
	}
	if l.config.Worktree.IsPRLanding() && !cook.autoMergePR && !cook.prMerged {
		l.logger.Info("skipping backlog done for unmerged PR", "order", orderID)
		return false
	}
	return true
}

func (l *Loop) runBacklogDoneIfEligible(ctx context.Context, cook *cookHandle) error {
	if !l.shouldCloseBacklogOnComplete(cook) {
		return nil
	}
	doneArgs := []string{cook.orderID}
	if cook.landedPRURL != "" {
		doneArgs = append(doneArgs, "Merged PR: "+cook.landedPRURL)
	}
	if _, err := l.deps.Adapter.Run(ctx, "backlog", "done", adapter.RunOptions{Args: doneArgs}); err != nil {
		if !isMissingAdapter(err) {
			return err
		}
	}
	return nil
}

func (l *Loop) worktreeBaseRef() string {
	if ref := strings.TrimSpace(l.config.Worktree.Base); ref != "" {
		return ref
	}
	return "main"
}

func (l *Loop) buildPROpts(cook *cookHandle) worktree.PROpts {
	orderID := strings.TrimSpace(cook.orderID)
	title := strings.TrimSpace(cook.orderTitle)
	if title == "" {
		title = cook.worktreeName
	}
	if orderID != "" && !strings.HasPrefix(strings.ToUpper(title), strings.ToUpper(orderID)) {
		title = fmt.Sprintf("[%s] %s", orderID, title)
	}

	var body strings.Builder
	if orderID != "" {
		order, hasOrder := l.canonical.Orders[orderID]
		planOnly := hasOrder && isPlanOnlyOrder(order)
		if magic := linearIssueMagicLine(orderID, planOnly); magic != "" {
			fmt.Fprintf(&body, "%s\n", magic)
		}
	}
	if len(cook.plan) > 0 {
		fmt.Fprintf(&body, "Spec: `%s`\n", strings.Join(cook.plan, "`, `"))
	}
	if cook.session != nil {
		if sm := l.readStageMessage(cook.session.ID()); sm != nil && strings.TrimSpace(sm.Message) != "" {
			fmt.Fprintf(&body, "\n### Quality Verdict\n%s\n", strings.TrimSpace(sm.Message))
		}
	}
	wtPath := l.worktreePath(cook.worktreeName)
	baseRef := l.worktreeBaseRef()
	if out, err := exec.Command("git", "-C", wtPath, "log", baseRef+"..HEAD", "--oneline").Output(); err == nil {
		if commits := strings.TrimSpace(string(out)); commits != "" {
			fmt.Fprintf(&body, "\n### Commits\n```\n%s\n```\n", commits)
		}
	}
	if orderID != "" {
		decisionRel := "docs/decisions/" + orderID + ".tsv"
		if _, err := os.Stat(filepath.Join(wtPath, decisionRel)); err == nil {
			fmt.Fprintf(&body, "\n### Decision Log\nSee `%s`.\n", decisionRel)
		}
	}

	return worktree.PROpts{
		OrderID:   orderID,
		Title:     title,
		Body:      strings.TrimSpace(body.String()),
		Base:      l.config.Worktree.Base,
		AutoMerge: cook.autoMergePR,
	}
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
func qualityHandoffContext(worktreePath, name, baseRef string) string {
	if strings.TrimSpace(baseRef) == "" {
		baseRef = "main"
	}
	out, err := exec.Command("git", "-C", worktreePath, "log", baseRef+"..HEAD", "--oneline").Output()
	if err != nil {
		return ""
	}
	lines := strings.TrimSpace(string(out))
	if lines == "" {
		return ""
	}
	commits := strings.Split(lines, "\n")
	return fmt.Sprintf(
		"You are reviewing the unmerged execution worktree %q (%d commit(s) ahead of %s):\n%s\n\nInspect `git diff %s..HEAD` directly. Do not commit code changes on this branch.",
		name, len(commits), baseRef, lines, baseRef,
	)
}

// refreshStaleCleanWorktree recreates a reused worktree/branch at current base
// when it has zero unmerged commits, a clean working tree, and sits behind base.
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
	baseRef := l.worktreeBaseRef()
	behindOut, err := exec.Command("git", "-C", wtPath, "rev-list", "--count", "HEAD.."+baseRef).Output()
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
