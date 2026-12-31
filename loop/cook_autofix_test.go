package loop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/poteto/noodle/config"
	"github.com/poteto/noodle/event"
	loopruntime "github.com/poteto/noodle/runtime"
)

func writeBlockingStageMessage(t *testing.T, runtimeDir, sessionID, message string) {
	t.Helper()
	sessDir := filepath.Join(runtimeDir, "sessions", sessionID)
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatalf("mkdir session: %v", err)
	}
	blocking := true
	payload, _ := json.Marshal(event.StageMessagePayload{
		Message:  message,
		Blocking: &blocking,
	})
	ev := event.Event{
		Type:      event.EventStageMessage,
		Payload:   payload,
		Timestamp: time.Now().UTC(),
		SessionID: sessionID,
	}
	line, _ := json.Marshal(ev)
	if err := os.WriteFile(filepath.Join(sessDir, "events.ndjson"), append(line, '\n'), 0o644); err != nil {
		t.Fatalf("write events.ndjson: %v", err)
	}
}

func TestQualityAutoFixLoopsOnSameWorktreeThenParksAfterCap(t *testing.T) {
	projectDir := t.TempDir()
	runtimeDir := filepath.Join(projectDir, ".noodle")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatalf("mkdir runtime: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.Mode = "supervised"
	cfg.Worktree.Landing = "pr"
	cfg.Review.MaxAutoFixRounds = 1

	wt := &fakeWorktree{
		hasUnmergedCommits: map[string]bool{"joi-20-0-execute": true},
		prURL:              "https://github.com/JoinedAI/app/pull/77",
	}
	l := New(projectDir, "noodle", cfg, Dependencies{
		Runtimes: map[string]loopruntime.Runtime{"process": newMockRuntime()},
		Worktree: wt,
		Adapter:  &fakeAdapterRunner{},
		Mise:     &fakeMise{},
		Monitor:  fakeMonitor{},
		Registry: handoffTestRegistry(),
		Now:      time.Now,
	})
	l.mergeQueue = nil

	order := Order{
		ID:     "JOI-20",
		Title:  "Fix race in seed staging",
		Status: OrderStatusActive,
		Stages: []Stage{
			{TaskKey: "execute", Skill: "execute", Provider: "claude", Model: "claude-opus-5-6", ReasoningLevel: "high", Status: StageStatusCompleted},
			{TaskKey: "quality", Skill: "quality", Provider: "codex", Model: "gpt-6.3-astra", ReasoningLevel: "high", Status: StageStatusActive},
		},
	}
	writeTestOrders(t, runtimeDir, OrdersFile{Orders: []Order{order}})
	l.syncCanonicalOrderFromLegacy(order)

	// Round 1: blocking quality rejection -> should auto-schedule [execute(reuse), quality] instead of parking.
	writeBlockingStageMessage(t, runtimeDir, "sess-q1", "Rejected: 1. race in staging dir")
	q1Cook := &cookHandle{
		cookIdentity: cookIdentity{orderID: "JOI-20", stageIndex: 1, stage: order.Stages[1]},
		worktreeName: "joi-20-0-execute",
		session:      &mockSession{id: "sess-q1", status: "completed", done: make(chan struct{})},
	}
	if err := l.handleCompletion(context.Background(), q1Cook, StageResultCompleted, "completed"); err != nil {
		t.Fatalf("handleCompletion q1: %v", err)
	}
	if len(l.cooks.pendingReview) != 0 {
		t.Fatalf("expected auto-fix instead of parking on round 1, got %#v", l.cooks.pendingReview)
	}
	if len(wt.cleaned) != 0 {
		t.Fatalf("expected worktree preserved for auto-fix, cleaned=%#v", wt.cleaned)
	}
	node := l.canonical.Orders["JOI-20"]
	if len(node.Stages) != 4 {
		t.Fatalf("expected 4 stages after auto-fix insertion, got %d", len(node.Stages))
	}
	if node.Stages[2].TaskKey != "execute" || node.Stages[2].Provider != "claude" || legacyExtraString(node.Stages[2].Extra, "reuse_worktree") != "joi-20-0-execute" {
		t.Fatalf("unexpected fix stage: %#v", node.Stages[2])
	}
	if !strings.Contains(node.Stages[2].Prompt, "race in staging dir") {
		t.Fatalf("fix prompt missing findings: %q", node.Stages[2].Prompt)
	}
	if node.Stages[3].TaskKey != "quality" || node.Stages[3].Provider != "codex" {
		t.Fatalf("unexpected re-quality stage: %#v", node.Stages[3])
	}

	// Spawn Stage 2 (fix execute) -> must reuse joi-20-0-execute worktree!
	orders, err := l.currentOrders()
	if err != nil {
		t.Fatalf("currentOrders: %v", err)
	}
	if err := l.spawnCook(context.Background(), dispatchCandidate{
		OrderID:    "JOI-20",
		StageIndex: 2,
		Stage:      orders.Orders[0].Stages[2],
	}, orders.Orders[0], spawnOptions{}); err != nil {
		t.Fatalf("spawn fix execute: %v", err)
	}
	fixCook := l.cooks.activeCooksByOrder["JOI-20"]
	if fixCook == nil || fixCook.worktreeName != "joi-20-0-execute" {
		t.Fatalf("fix cook worktree = %#v, want joi-20-0-execute", fixCook)
	}
	delete(l.cooks.activeCooksByOrder, "JOI-20")

	// Fix completes -> defers to Stage 3 (re-quality).
	if err := l.handleCompletion(context.Background(), fixCook, StageResultCompleted, "completed"); err != nil {
		t.Fatalf("complete fix cook: %v", err)
	}

	// Round 2 (exceeds MaxAutoFixRounds=1): blocking rejection -> parks in /reviews for human!
	writeBlockingStageMessage(t, runtimeDir, "sess-q2", "Rejected: still broken")
	q2Cook := &cookHandle{
		cookIdentity: cookIdentity{orderID: "JOI-20", stageIndex: 3, stage: orders.Orders[0].Stages[3]},
		worktreeName: "joi-20-0-execute",
		session:      &mockSession{id: "sess-q2", status: "completed", done: make(chan struct{})},
	}
	if err := l.handleCompletion(context.Background(), q2Cook, StageResultCompleted, "completed"); err != nil {
		t.Fatalf("handleCompletion q2: %v", err)
	}
	if _, parked := l.cooks.pendingReview["JOI-20"]; !parked {
		t.Fatal("expected JOI-20 parked in pendingReview once MaxAutoFixRounds exhausted")
	}
}

func TestQualityAutoFixSkipsExplicitEscalation(t *testing.T) {
	projectDir := t.TempDir()
	runtimeDir := filepath.Join(projectDir, ".noodle")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatalf("mkdir runtime: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.Review.MaxAutoFixRounds = 2
	l := New(projectDir, "noodle", cfg, Dependencies{
		Runtimes: map[string]loopruntime.Runtime{"process": newMockRuntime()},
		Worktree: &fakeWorktree{hasUnmergedCommits: map[string]bool{"joi-21-0-execute": true}},
		Adapter:  &fakeAdapterRunner{},
		Mise:     &fakeMise{},
		Monitor:  fakeMonitor{},
		Registry: handoffTestRegistry(),
		Now:      time.Now,
	})

	order := Order{
		ID:     "JOI-21",
		Status: OrderStatusActive,
		Stages: []Stage{
			{TaskKey: "execute", Skill: "execute", Provider: "claude", Model: "claude-opus-5-6", Status: StageStatusCompleted},
			{TaskKey: "quality", Skill: "quality", Provider: "codex", Model: "gpt-6.3-astra", Status: StageStatusActive},
		},
	}
	writeTestOrders(t, runtimeDir, OrdersFile{Orders: []Order{order}})
	l.syncCanonicalOrderFromLegacy(order)

	writeBlockingStageMessage(t, runtimeDir, "sess-esc", "ESCALATE: Hard Invariant conflict with MISSION.md")
	qCook := &cookHandle{
		cookIdentity: cookIdentity{orderID: "JOI-21", stageIndex: 1, stage: order.Stages[1]},
		worktreeName: "joi-21-0-execute",
		session:      &mockSession{id: "sess-esc", status: "completed", done: make(chan struct{})},
	}
	if err := l.handleCompletion(context.Background(), qCook, StageResultCompleted, "completed"); err != nil {
		t.Fatalf("handleCompletion escalation: %v", err)
	}
	if _, parked := l.cooks.pendingReview["JOI-21"]; !parked {
		t.Fatal("expected ESCALATE rejection to bypass auto-fix and park directly in pendingReview")
	}
	if got := len(l.canonical.Orders["JOI-21"].Stages); got != 2 {
		t.Fatalf("expected no auto-fix stages appended on escalation, got %d", got)
	}
}
