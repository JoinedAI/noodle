package loop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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
	l.logger.Info("backlog changed, waking active scheduler", "summary", summary)
	msg := fmt.Sprintf("[backlog_changed] Backlog updated (%s). Re-read .noodle/mise.json and write .noodle/orders-next.json if independent non-overlapping work can be scheduled within resources.available.", summary)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := controller.SendMessage(ctx, msg); err != nil {
			l.logger.Warn("failed to wake scheduler on backlog change", "err", err)
		}
	}()
}
