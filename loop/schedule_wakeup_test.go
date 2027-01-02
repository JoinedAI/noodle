package loop

import (
	"context"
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

func TestBaseBranchAdvanceWakesActiveSteerableScheduler(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	cfg := config.DefaultConfig()
	cfg.Worktree.Landing = "pr"
	cfg.Worktree.Base = "origin/main"

	l := New(t.TempDir(), "noodle", cfg, Dependencies{
		Runtimes: map[string]loopruntime.Runtime{"process": newMockRuntime()},
		Worktree: &fakeWorktree{},
		Adapter:  &fakeAdapterRunner{},
		Mise:     &fakeMise{},
		Monitor:  fakeMonitor{},
		Registry: handoffTestRegistry(),
		Now:      func() time.Time { return now },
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

	remoteSHA := "1111111aaaaaaa"
	resolveCalls := 0
	fetchCalls := 0
	l.TestBaseRefResolver = func(_ context.Context, _, remote, branch string) (string, error) {
		resolveCalls++
		if remote != "origin" || branch != "main" {
			t.Fatalf("unexpected remote/branch: %s/%s", remote, branch)
		}
		return remoteSHA, nil
	}
	l.TestBaseRefFetcher = func(_ context.Context, _, _, _ string) error {
		fetchCalls++
		return nil
	}

	readSent := func() (int, string) {
		ctrl.mu.Lock()
		defer ctrl.mu.Unlock()
		return ctrl.sendCalls, ctrl.lastSentMessage
	}

	// First check seeds baseline without waking or fetching.
	l.reconcileBaseBranch(context.Background())
	time.Sleep(20 * time.Millisecond)
	if resolveCalls != 1 || fetchCalls != 0 {
		t.Fatalf("seed check: resolve=%d fetch=%d, want 1/0", resolveCalls, fetchCalls)
	}
	if n, msg := readSent(); n != 0 {
		t.Fatalf("expected no wakeup on seed, got %d (%q)", n, msg)
	}

	// Within 30s throttle window, resolver is skipped even if remote changed.
	remoteSHA = "2222222bbbbbbb"
	now = now.Add(10 * time.Second)
	l.reconcileBaseBranch(context.Background())
	if resolveCalls != 1 {
		t.Fatalf("expected throttled skip, got resolveCalls=%d", resolveCalls)
	}

	// After 30s, changed SHA triggers fetch and wakes the scheduler.
	now = now.Add(25 * time.Second)
	l.reconcileBaseBranch(context.Background())
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if n, _ := readSent(); n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if fetchCalls != 1 {
		t.Fatalf("expected 1 fetch call on SHA change, got %d", fetchCalls)
	}
	n, msg := readSent()
	if n != 1 {
		t.Fatalf("expected 1 wakeup message, got %d (%q)", n, msg)
	}
	if !strings.Contains(msg, "[main_advanced]") || !strings.Contains(msg, "1111111") || !strings.Contains(msg, "2222222") {
		t.Fatalf("unexpected wakeup message: %q", msg)
	}

	// Subsequent check with same SHA does not wake again.
	now = now.Add(35 * time.Second)
	l.reconcileBaseBranch(context.Background())
	time.Sleep(20 * time.Millisecond)
	if n2, _ := readSent(); n2 != 1 {
		t.Fatalf("expected no duplicate wakeup on unchanged SHA, got %d", n2)
	}
}

func TestReconcileStaleDispatchStagesRecoversFailedScheduleOrder(t *testing.T) {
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

	// Simulate graceful shutdown cancelling the active schedule cook and marking
	// the schedule order failed in both canonical state and orders.json.
	l.canonical.Orders[scheduleOrderID] = state.OrderNode{
		OrderID: scheduleOrderID,
		Status:  state.OrderFailed,
		Stages: []state.StageNode{{
			StageIndex: 0,
			TaskKey:    scheduleOrderID,
			Skill:      "schedule",
			Status:     state.StageFailed,
		}},
	}
	l.canonicalLoaded = true
	failedLegacy := OrdersFile{
		Orders: []Order{{
			ID:     scheduleOrderID,
			Title:  "scheduling tasks based on your backlog",
			Status: OrderStatusFailed,
			Stages: []Stage{{
				TaskKey:  scheduleOrderID,
				Skill:    "schedule",
				Provider: "claude",
				Model:    "claude-opus-5-6",
				Status:   StageStatusFailed,
			}},
		}},
	}
	writeTestOrders(t, runtimeDir, failedLegacy)

	if err := l.reconcileStaleDispatchStages(); err != nil {
		t.Fatalf("reconcileStaleDispatchStages: %v", err)
	}

	gotCanonical := l.canonical.Orders[scheduleOrderID]
	if gotCanonical.Status.IsTerminal() {
		t.Fatalf("canonical schedule status = %q, want non-terminal active/pending", gotCanonical.Status)
	}
	if gotCanonical.Stages[0].Status != state.StagePending {
		t.Fatalf("canonical schedule stage[0] status = %q, want %q", gotCanonical.Stages[0].Status, state.StagePending)
	}
	plan := dispatch.PlanDispatches(l.canonical, 3, nil)
	if len(plan.Candidates) != 1 || plan.Candidates[0].OrderID != scheduleOrderID {
		t.Fatalf("expected schedule to be dispatchable after startup recovery, got candidates=%#v", plan.Candidates)
	}

	gotLegacy, err := l.currentOrders()
	if err != nil {
		t.Fatalf("currentOrders: %v", err)
	}
	if len(gotLegacy.Orders) != 1 || gotLegacy.Orders[0].Status != OrderStatusActive || gotLegacy.Orders[0].Stages[0].Status != StageStatusPending {
		t.Fatalf("unexpected legacy orders after recovery: %+v", gotLegacy.Orders)
	}
}
