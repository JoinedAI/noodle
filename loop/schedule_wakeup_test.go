package loop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/poteto/noodle/adapter"
	"github.com/poteto/noodle/config"
	"github.com/poteto/noodle/internal/dispatch"
	"github.com/poteto/noodle/internal/state"
	"github.com/poteto/noodle/mise"
	loopruntime "github.com/poteto/noodle/runtime"
)

func TestBacklogChangeWakesActiveSteerableScheduler(t *testing.T) {
	projectDir := t.TempDir()
	runtimeDir := filepath.Join(projectDir, ".noodle")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatalf("mkdir runtime: %v", err)
	}

	cfg := config.DefaultConfig()
	l := New(projectDir, "noodle", cfg, Dependencies{
		Runtimes: map[string]loopruntime.Runtime{"process": newMockRuntime()},
		Worktree: &fakeWorktree{},
		Adapter:  &fakeAdapterRunner{},
		Mise:     &fakeMise{},
		Monitor:  fakeMonitor{},
		Registry: handoffTestRegistry(),
		Now:      time.Now,
	})

	ctrl := &mockController{steerable: true}
	schedSess := &steerableSession{
		mockSession: &mockSession{id: "schedule-1", status: "running", done: make(chan struct{})},
		ctrl:        ctrl,
	}
	l.cooks.activeCooksByOrder[scheduleOrderID] = &cookHandle{
		cookIdentity: cookIdentity{
			orderID: scheduleOrderID,
			stage:   Stage{TaskKey: scheduleOrderID, Skill: "schedule"},
		},
		session: schedSess,
	}

	orders := OrdersFile{Orders: []Order{scheduleOrder(cfg, "")}}

	readSent := func() (int, string) {
		ctrl.mu.Lock()
		defer ctrl.mu.Unlock()
		return ctrl.sendCalls, ctrl.lastSentMessage
	}

	// First cycle seeds baseline without waking the just-booted scheduler.
	brief1 := mise.Brief{
		Backlog: []adapter.BacklogItem{
			{ID: "JOI-3", Title: "Sim worlds", Status: "in_progress"},
		},
	}
	if _, err := l.ensureScheduleIfNeeded(brief1, &orders, true); err != nil {
		t.Fatalf("cycle 1: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if n, msg := readSent(); n != 0 {
		t.Fatalf("expected zero messages on baseline cycle, got %d (%q)", n, msg)
	}

	// Second cycle with same backlog should not spam the scheduler.
	if _, err := l.ensureScheduleIfNeeded(brief1, &orders, false); err != nil {
		t.Fatalf("cycle 2: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if n, msg := readSent(); n != 0 {
		t.Fatalf("expected zero messages on unchanged backlog, got %d (%q)", n, msg)
	}

	// Third cycle adds a new Todo -> wakes the steerable scheduler immediately.
	brief2 := mise.Brief{
		Backlog: []adapter.BacklogItem{
			{ID: "JOI-3", Title: "Sim worlds", Status: "in_progress"},
			{ID: "JOI-16", Title: "Remove any SMS integration", Status: "open", Extra: map[string]any{"state": "Todo"}},
		},
	}
	if _, err := l.ensureScheduleIfNeeded(brief2, &orders, true); err != nil {
		t.Fatalf("cycle 3: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if n, _ := readSent(); n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	n, msg := readSent()
	if n != 1 {
		t.Fatalf("expected 1 wakeup message, got %d (%q)", n, msg)
	}
	if !strings.Contains(msg, "[backlog_changed]") || !strings.Contains(msg, "JOI-16") {
		t.Fatalf("unexpected wakeup message: %q", msg)
	}
}

func TestWorkOrderConcurrencyExcludesSchedulerAndParkedReviews(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Concurrency.MaxConcurrency = 3
	l := New(t.TempDir(), "noodle", cfg, Dependencies{
		Runtimes: map[string]loopruntime.Runtime{"process": newMockRuntime()},
		Worktree: &fakeWorktree{},
		Adapter:  &fakeAdapterRunner{},
		Mise:     &fakeMise{},
		Monitor:  fakeMonitor{},
		Registry: handoffTestRegistry(),
		Now:      time.Now,
	})

	// 1 scheduler + 2 work cooks => still below max_concurrency=3.
	l.cooks.activeCooksByOrder[scheduleOrderID] = &cookHandle{
		cookIdentity: cookIdentity{orderID: scheduleOrderID, stage: Stage{TaskKey: "schedule"}},
	}
	l.cooks.activeCooksByOrder["JOI-1"] = &cookHandle{
		cookIdentity: cookIdentity{orderID: "JOI-1", stage: Stage{TaskKey: "execute"}},
	}
	l.cooks.activeCooksByOrder["JOI-2"] = &cookHandle{
		cookIdentity: cookIdentity{orderID: "JOI-2", stage: Stage{TaskKey: "execute"}},
	}
	if l.atMaxConcurrency() {
		t.Fatalf("expected atMaxConcurrency=false with 1 scheduler + 2 cooks (cap 3)")
	}

	// Adding 3rd work cook reaches cap 3.
	l.cooks.activeCooksByOrder["JOI-3"] = &cookHandle{
		cookIdentity: cookIdentity{orderID: "JOI-3", stage: Stage{TaskKey: "quality"}},
	}
	if !l.atMaxConcurrency() {
		t.Fatalf("expected atMaxConcurrency=true with 1 scheduler + 3 cooks (cap 3)")
	}

	// Canonical dispatch planner: 1 running scheduler + 2 parked StageReview PRs + 1 running cook
	// still leaves 2 work-order slots open (maxConcurrent=3).
	st := state.State{
		Orders: map[string]state.OrderNode{
			"schedule": {
				OrderID: "schedule",
				Status:  state.OrderActive,
				Stages:  []state.StageNode{{StageIndex: 0, TaskKey: "schedule", Skill: "schedule", Status: state.StageRunning}},
			},
			"PR-1": {
				OrderID: "PR-1",
				Status:  state.OrderActive,
				Stages:  []state.StageNode{{StageIndex: 0, TaskKey: "quality", Status: state.StageReview}},
			},
			"PR-2": {
				OrderID: "PR-2",
				Status:  state.OrderActive,
				Stages:  []state.StageNode{{StageIndex: 0, TaskKey: "quality", Status: state.StageReview}},
			},
			"WORK-1": {
				OrderID: "WORK-1",
				Status:  state.OrderActive,
				Stages:  []state.StageNode{{StageIndex: 0, TaskKey: "execute", Status: state.StageRunning}},
			},
			"WORK-2": {
				OrderID: "WORK-2",
				Status:  state.OrderActive,
				Stages:  []state.StageNode{{StageIndex: 0, TaskKey: "execute", Status: state.StagePending}},
			},
			"WORK-3": {
				OrderID: "WORK-3",
				Status:  state.OrderActive,
				Stages:  []state.StageNode{{StageIndex: 0, TaskKey: "execute", Status: state.StagePending}},
			},
			"WORK-4": {
				OrderID: "WORK-4",
				Status:  state.OrderActive,
				Stages:  []state.StageNode{{StageIndex: 0, TaskKey: "execute", Status: state.StagePending}},
			},
		},
	}
	plan := dispatch.PlanDispatches(st, 3, map[string]string{"PR-1": "pending_review", "PR-2": "pending_review"})
	if len(plan.Candidates) != 2 {
		t.Fatalf("expected 2 work candidates (3 cap - 1 running work cook), got %d: %#v", len(plan.Candidates), plan.Candidates)
	}
	if plan.CapacityRemaining != 0 {
		t.Fatalf("expected CapacityRemaining=0, got %d", plan.CapacityRemaining)
	}
}
