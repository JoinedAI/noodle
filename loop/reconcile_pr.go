package loop

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/poteto/noodle/internal/ingest"
	"github.com/poteto/noodle/worktree"
)

const prReconcileInterval = 30 * time.Second

var linearIDPrefixPattern = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]*-[0-9]+)(.*)$`)

// parseLinearOrderID extracts the base Linear issue identifier (e.g. "JOI-3")
// and whether the order ID carries a sub-phase suffix (e.g. "JOI-3-phase-1").
func parseLinearOrderID(orderID string) (issueID string, isSubOrder bool, ok bool) {
	trimmed := strings.TrimSpace(orderID)
	matches := linearIDPrefixPattern.FindStringSubmatch(trimmed)
	if len(matches) != 3 {
		return "", false, false
	}
	return strings.ToUpper(matches[1]), strings.TrimSpace(matches[2]) != "", true
}

// linearIssueMagicLine returns the appropriate Linear GitHub magic-word line
// for a PR body:
//   - "Refs <ID>" for plan/spec-only orders (links without closing)
//   - "Part of <ID>" for multi-phase sub-orders (links & tracks progress without closing)
//   - "Closes <ID>" for full-ticket implementation orders (auto-closes on merge)
func linearIssueMagicLine(orderID string, planOnly bool) string {
	issueID, isSubOrder, ok := parseLinearOrderID(orderID)
	if !ok {
		if trimmed := strings.TrimSpace(orderID); trimmed != "" {
			return fmt.Sprintf("Order: `%s`", trimmed)
		}
		return ""
	}
	if planOnly {
		return "Refs " + issueID
	}
	if isSubOrder {
		return "Part of " + issueID
	}
	return "Closes " + issueID
}

func (l *Loop) prBranchForCook(cook *cookHandle) string {
	if cook == nil {
		return ""
	}
	return worktree.PRBranchName(l.config.Worktree.PRBranchPrefix, cook.orderID, cook.worktreeName)
}

func (l *Loop) prReviewReason(cook *cookHandle) string {
	if cook != nil && cook.session != nil {
		if sm := l.readStageMessage(cook.session.ID()); sm != nil && strings.TrimSpace(sm.Message) != "" {
			return strings.TrimSpace(sm.Message)
		}
	}
	if cook != nil && cook.landedPRURL != "" {
		return "Pull request open for review: " + cook.landedPRURL
	}
	return "Pull request open for review"
}

// parkPRPendingReview parks an open GitHub pull request in Noodle's unified
// Reviews queue (kind="pr") so humans can inspect its diff, merge it, request
// changes, or close it directly from /reviews while Noodle keeps dispatching
// independent orders.
func (l *Loop) parkPRPendingReview(cook *cookHandle, prURL, prBranch, reason string) error {
	if err := l.ensureCanonicalOrderFromOrders(cook.orderID); err != nil {
		return err
	}
	payload := l.reviewPayloadForCook(cook, reason)
	payload["review_kind"] = "pr"
	payload["pr_url"] = strings.TrimSpace(prURL)
	payload["pr_number"] = worktree.ParsePRNumber(prURL)
	payload["pr_branch"] = strings.TrimSpace(prBranch)
	payload["worktree_name"] = ""
	payload["worktree_path"] = ""

	if err := l.emitEventChecked(ingest.EventStageReviewParked, payload); err != nil {
		return err
	}
	if err := l.mirrorLegacyOrderFromCanonical(cook.orderID); err != nil {
		return err
	}
	if err := l.syncPendingReviewProjection(); err != nil {
		return err
	}
	if strings.TrimSpace(prURL) != "" {
		l.runOptionalBacklogHook(context.Background(), "review", cook.orderID, "Opened PR: "+strings.TrimSpace(prURL))
	}
	l.forwardToScheduler(cook, "pr_opened", fmt.Sprintf("Opened PR %s (%s). Review parked in /reviews; independent non-overlapping tickets may continue.", strings.TrimSpace(prURL), strings.TrimSpace(prBranch)), nil)
	return nil
}

// finalizeMergeSuccess runs on the main loop goroutine after mergeCookWorktree
// finishes cleanly. In supervised PR mode (PR opened, not yet merged), it parks
// a PR-backed review instead of completing the order prematurely.
func (l *Loop) finalizeMergeSuccess(ctx context.Context, cook *cookHandle, msg *string) error {
	if l.config.Worktree.IsPRLanding() && !cook.prMerged && strings.TrimSpace(cook.landedPRURL) != "" {
		reason := l.prReviewReason(cook)
		if msg != nil && strings.TrimSpace(*msg) != "" {
			reason = strings.TrimSpace(*msg)
		}
		return l.parkPRPendingReview(cook, cook.landedPRURL, cook.landedPRBranch, reason)
	}
	if err := l.emitEventChecked(ingest.EventMergeCompleted, map[string]any{
		"order_id":    cook.orderID,
		"stage_index": cook.stageIndex,
	}); err != nil {
		return err
	}
	return l.advanceAndPersist(ctx, cook, msg)
}

// reconcilePendingPRReviews checks open GitHub PR reviews against remote state
// (throttled every 30s) so PRs merged or closed externally on GitHub clear from
// /reviews and close Linear automatically.
func (l *Loop) reconcilePendingPRReviews(ctx context.Context) error {
	if len(l.cooks.pendingReview) == 0 || l.deps.Worktree == nil {
		return nil
	}
	var prOrders []string
	for id, pending := range l.cooks.pendingReview {
		if pending != nil && pending.isPRReview() && strings.TrimSpace(pending.prURL) != "" {
			prOrders = append(prOrders, id)
		}
	}
	if len(prOrders) == 0 {
		return nil
	}
	now := l.deps.Now()
	if !l.lastPRReconcile.IsZero() && now.Sub(l.lastPRReconcile) < prReconcileInterval {
		return nil
	}
	l.lastPRReconcile = now
	sort.Strings(prOrders)

	for _, orderID := range prOrders {
		pending, ok := l.cooks.pendingReview[orderID]
		if !ok || pending == nil || strings.TrimSpace(pending.prURL) == "" {
			continue
		}
		prState, err := l.deps.Worktree.PRStatus(pending.prURL)
		if err != nil {
			l.logger.Debug("PR status check failed", "order", orderID, "pr_url", pending.prURL, "err", err)
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(prState)) {
		case worktree.PRStateMerged:
			if err := l.completePRReviewAsMerged(ctx, pending, "merged externally on GitHub"); err != nil {
				return err
			}
		case worktree.PRStateClosed:
			if err := l.dismissPRReviewAsClosed(pending, "closed externally on GitHub"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *pendingReviewCook) isPRReview() bool {
	if p == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(p.reviewKind), "pr") || strings.TrimSpace(p.prURL) != ""
}

func (l *Loop) completePRReviewAsMerged(ctx context.Context, pending *pendingReviewCook, reason string) error {
	if err := l.ensureCanonicalOrderFromOrders(pending.orderID); err != nil {
		return err
	}
	cook := &cookHandle{
		cookIdentity:   pending.cookIdentity,
		orderStatus:    OrderStatusActive,
		landedPRURL:    pending.prURL,
		landedPRBranch: pending.prBranch,
		prMerged:       true,
		session:        &adoptedSession{id: pending.sessionID, status: "completed"},
	}
	if err := l.emitEventChecked(ingest.EventStageReviewApproved, map[string]any{
		"order_id":    cook.orderID,
		"stage_index": cook.stageIndex,
		"reason":      reason,
	}); err != nil {
		return err
	}
	if err := l.emitEventChecked(ingest.EventStageCompleted, l.mergeLifecyclePayload(cook, false)); err != nil {
		return err
	}
	if err := l.advanceAndPersist(ctx, cook); err != nil {
		return err
	}
	l.logger.Info("PR review completed as merged", "order", cook.orderID, "pr_url", cook.landedPRURL, "reason", reason)
	l.forwardToScheduler(cook, "pr_merged", fmt.Sprintf("PR merged: %s (%s)", cook.landedPRURL, reason), nil)
	return l.syncPendingReviewProjection()
}

func (l *Loop) dismissPRReviewAsClosed(pending *pendingReviewCook, reason string) error {
	if err := l.ensureCanonicalOrderFromOrders(pending.orderID); err != nil {
		return err
	}
	if err := l.emitEventChecked(ingest.EventStageReviewRejected, map[string]any{
		"order_id":    pending.orderID,
		"stage_index": pending.stageIndex,
		"reason":      reason,
	}); err != nil {
		return err
	}
	if err := l.mirrorLegacyOrderFromCanonical(pending.orderID); err != nil {
		return err
	}
	if err := l.syncPendingReviewProjection(); err != nil {
		return err
	}
	cook := &cookHandle{
		cookIdentity: pending.cookIdentity,
		session:      &adoptedSession{id: pending.sessionID, status: "completed"},
	}
	l.logger.Info("PR review cleared as closed", "order", pending.orderID, "pr_url", pending.prURL, "reason", reason)
	l.forwardToScheduler(cook, "pr_closed", fmt.Sprintf("PR closed without merge: %s (%s)", pending.prURL, reason), nil)
	return nil
}
