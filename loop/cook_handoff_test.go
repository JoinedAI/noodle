package loop

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/poteto/noodle/config"
	"github.com/poteto/noodle/internal/state"
	"github.com/poteto/noodle/internal/taskreg"
	loopruntime "github.com/poteto/noodle/runtime"
	"github.com/poteto/noodle/skill"
	"github.com/poteto/noodle/worktree"
)

func handoffTestRegistry() taskreg.Registry {
	return taskreg.NewFromSkills([]skill.SkillMeta{
		{Name: "schedule", Path: "/skills/schedule", Frontmatter: skill.Frontmatter{Schedule: "When queue is empty"}},
		{Name: "plan", Path: "/skills/plan", Frontmatter: skill.Frontmatter{Schedule: "When item needs spec"}},
		{Name: "execute", Path: "/skills/execute", Frontmatter: skill.Frontmatter{Schedule: "When item is ready"}},
		{Name: "quality", Path: "/skills/quality", Frontmatter: skill.Frontmatter{Schedule: "After execute"}},
	})
}

func TestExecuteDefersMergeAndHandsOffWorktreeToQuality(t *testing.T) {
	projectDir := t.TempDir()
	runtimeDir := filepath.Join(projectDir, ".noodle")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatalf("mkdir runtime: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.Mode = "supervised"
	wt := &fakeWorktree{
		hasUnmergedCommits: map[string]bool{
			"joi-5-0-execute": true,
		},
	}
	rt := newMockRuntime()
	adapterRunner := &fakeAdapterRunner{}
	l := New(projectDir, "noodle", cfg, Dependencies{
		Runtimes: map[string]loopruntime.Runtime{"process": rt},
		Worktree: wt,
		Adapter:  adapterRunner,
		Mise:     &fakeMise{},
		Monitor:  fakeMonitor{},
		Registry: handoffTestRegistry(),
		Now:      time.Now,
	})

	order := Order{
		ID:     "JOI-5",
		Status: OrderStatusActive,
		Stages: []Stage{
			{TaskKey: "execute", Skill: "execute", Provider: "claude", Model: "claude-opus-5-6", Status: StageStatusPending},
			{TaskKey: "quality", Skill: "quality", Provider: "codex", Model: "gpt-6.3-astra", Status: StageStatusPending},
		},
	}
	l.mergeQueue = nil
	writeTestOrders(t, runtimeDir, OrdersFile{Orders: []Order{order}})
	l.syncCanonicalOrderFromLegacy(order)

	// Stage 0 (execute) spawns on joi-5-0-execute.
	if err := l.spawnCook(context.Background(), dispatchCandidate{
		OrderID:    "JOI-5",
		StageIndex: 0,
		Stage:      order.Stages[0],
	}, order, spawnOptions{}); err != nil {
		t.Fatalf("spawn execute: %v", err)
	}
	execCook := l.cooks.activeCooksByOrder["JOI-5"]
	if execCook == nil || execCook.worktreeName != "joi-5-0-execute" {
		t.Fatalf("execute cook = %#v, want worktree joi-5-0-execute", execCook)
	}
	delete(l.cooks.activeCooksByOrder, "JOI-5")

	// Stage 0 completes with commits -> deferred for quality, NOT merged, NOT parked, NOT cleaned.
	if err := l.handleCompletion(context.Background(), execCook, StageResultCompleted, "completed"); err != nil {
		t.Fatalf("complete execute: %v", err)
	}
	if len(wt.merged) != 0 {
		t.Fatalf("execute merged before quality: %#v", wt.merged)
	}
	if len(wt.cleaned) != 0 {
		t.Fatalf("execute worktree cleaned before quality: %#v", wt.cleaned)
	}
	if len(l.cooks.pendingReview) != 0 {
		t.Fatalf("execute parked before quality: %#v", l.cooks.pendingReview)
	}

	// Stage 1 (quality) spawns on the SAME unmerged execute worktree.
	if err := l.spawnCook(context.Background(), dispatchCandidate{
		OrderID:    "JOI-5",
		StageIndex: 1,
		Stage:      order.Stages[1],
	}, order, spawnOptions{}); err != nil {
		t.Fatalf("spawn quality: %v", err)
	}
	qualCook := l.cooks.activeCooksByOrder["JOI-5"]
	if qualCook == nil || qualCook.worktreeName != "joi-5-0-execute" {
		t.Fatalf("quality cook worktree = %q, want joi-5-0-execute", qualCook.worktreeName)
	}
	delete(l.cooks.activeCooksByOrder, "JOI-5")

	// Stage 1 completes without blocking -> parks ONCE in supervised mode with execute's worktree.
	if err := l.handleCompletion(context.Background(), qualCook, StageResultCompleted, "completed"); err != nil {
		t.Fatalf("complete quality: %v", err)
	}
	pr, ok := l.cooks.pendingReview["JOI-5"]
	if !ok {
		t.Fatal("expected single pending review after quality passed in supervised mode")
	}
	if pr.worktreeName != "joi-5-0-execute" {
		t.Fatalf("pending review worktree = %q, want joi-5-0-execute", pr.worktreeName)
	}
	if len(adapterRunner.doneCalls) != 0 {
		t.Fatalf("backlog done called before human merge: %#v", adapterRunner.doneCalls)
	}

	// Human approves merge -> merges execute's branch and calls backlog done.
	if err := l.controlMerge("JOI-5"); err != nil {
		t.Fatalf("controlMerge: %v", err)
	}
	if !slices.Equal(wt.merged, []string{"joi-5-0-execute"}) {
		t.Fatalf("merged = %#v, want [joi-5-0-execute]", wt.merged)
	}
	if !slices.Equal(adapterRunner.doneCalls, []string{"JOI-5"}) {
		t.Fatalf("doneCalls = %#v, want [JOI-5]", adapterRunner.doneCalls)
	}
}

func TestStandaloneQualityCleansUpZeroDiffWorktree(t *testing.T) {
	projectDir := t.TempDir()
	runtimeDir := filepath.Join(projectDir, ".noodle")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatalf("mkdir runtime: %v", err)
	}

	wt := &fakeWorktree{
		hasUnmergedCommits: map[string]bool{
			"joi-9-0-quality": false,
		},
	}
	l := New(projectDir, "noodle", config.DefaultConfig(), Dependencies{
		Runtimes: map[string]loopruntime.Runtime{"process": newMockRuntime()},
		Worktree: wt,
		Adapter:  &fakeAdapterRunner{},
		Mise:     &fakeMise{},
		Monitor:  fakeMonitor{},
		Registry: handoffTestRegistry(),
		Now:      time.Now,
	})

	order := testOrder("JOI-9", "quality", "quality", "codex", "gpt-6.3-astra")
	writeTestOrders(t, runtimeDir, OrdersFile{Orders: []Order{order}})
	l.syncCanonicalOrderFromLegacy(order)

	cook := &cookHandle{
		cookIdentity: cookIdentity{orderID: "JOI-9", stageIndex: 0, stage: order.Stages[0]},
		session:      &mockSession{id: "sess-q", status: "completed", done: make(chan struct{})},
		worktreeName: "joi-9-0-quality",
	}
	if err := l.handleCompletion(context.Background(), cook, StageResultCompleted, "completed"); err != nil {
		t.Fatalf("handleCompletion: %v", err)
	}
	if !slices.Equal(wt.cleaned, []string{"joi-9-0-quality"}) {
		t.Fatalf("cleaned = %#v, want [joi-9-0-quality]", wt.cleaned)
	}
}

func TestPlanOnlyOrderSkipsBacklogDoneAndAllowsRepromotion(t *testing.T) {
	projectDir := t.TempDir()
	runtimeDir := filepath.Join(projectDir, ".noodle")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatalf("mkdir runtime: %v", err)
	}

	wt := &fakeWorktree{
		hasUnmergedCommits: map[string]bool{"joi-3-0-plan": true},
	}
	adapterRunner := &fakeAdapterRunner{}
	cfg := config.DefaultConfig()
	cfg.Mode = "auto"
	l := New(projectDir, "noodle", cfg, Dependencies{
		Runtimes: map[string]loopruntime.Runtime{"process": newMockRuntime()},
		Worktree: wt,
		Adapter:  adapterRunner,
		Mise:     &fakeMise{},
		Monitor:  fakeMonitor{},
		Registry: handoffTestRegistry(),
		Now:      time.Now,
	})

	planOrder := testOrder("JOI-3", "plan", "plan", "claude", "claude-opus-5-6")
	l.mergeQueue = nil
	writeTestOrders(t, runtimeDir, OrdersFile{Orders: []Order{planOrder}})
	l.syncCanonicalOrderFromLegacy(planOrder)

	cook := &cookHandle{
		cookIdentity: cookIdentity{orderID: "JOI-3", stageIndex: 0, stage: planOrder.Stages[0]},
		session:      &mockSession{id: "sess-plan", status: "completed", done: make(chan struct{})},
		worktreeName: "joi-3-0-plan",
	}
	if err := l.handleCompletion(context.Background(), cook, StageResultCompleted, "completed"); err != nil {
		t.Fatalf("complete plan order: %v", err)
	}
	if len(adapterRunner.doneCalls) != 0 {
		t.Fatalf("plan-only order called backlog done: %#v", adapterRunner.doneCalls)
	}
	if got := l.canonical.Orders["JOI-3"].Status; got != state.OrderCompleted {
		t.Fatalf("plan order canonical status = %q, want completed", got)
	}

	// Re-scheduling the same ticket ID for execute -> quality must reset attempts cleanly.
	execOrder := Order{
		ID:     "JOI-3",
		Status: OrderStatusActive,
		Stages: []Stage{
			{TaskKey: "execute", Skill: "execute", Provider: "claude", Model: "claude-opus-5-6", Status: StageStatusPending},
			{TaskKey: "quality", Skill: "quality", Provider: "codex", Model: "gpt-6.3-astra", Status: StageStatusPending},
		},
	}
	l.syncCanonicalOrderFromLegacy(execOrder)
	node := l.canonical.Orders["JOI-3"]
	if node.Status != state.OrderActive {
		t.Fatalf("re-promoted status = %q, want active", node.Status)
	}
	if len(node.Stages) != 2 || node.Stages[0].TaskKey != "execute" || len(node.Stages[0].Attempts) != 0 {
		t.Fatalf("re-promoted stages = %#v, want fresh [execute, quality]", node.Stages)
	}
}

func TestRefreshStaleCleanWorktreeRebasesToMain(t *testing.T) {
	projectDir := t.TempDir()
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit(projectDir, "init", "-b", "main")
	runGit(projectDir, "config", "user.email", "test@example.com")
	runGit(projectDir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(projectDir, "README.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	runGit(projectDir, "add", "README.md")
	runGit(projectDir, "commit", "-m", "init")

	wtApp := &worktree.App{
		Root:           projectDir,
		Quiet:          true,
		SkipDepInstall: true,
	}

	if err := wtApp.Create("stale-wt"); err != nil {
		t.Fatalf("create stale-wt: %v", err)
	}

	// Advance main by one commit while stale-wt stays at v1 with zero unmerged commits.
	if err := os.WriteFile(filepath.Join(projectDir, "README.md"), []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("write v2: %v", err)
	}
	runGit(projectDir, "add", "README.md")
	runGit(projectDir, "commit", "-m", "advance main")

	l := New(projectDir, "noodle", config.DefaultConfig(), Dependencies{
		Runtimes: map[string]loopruntime.Runtime{"process": newMockRuntime()},
		Worktree: wtApp,
		Adapter:  &fakeAdapterRunner{},
		Mise:     &fakeMise{},
		Monitor:  fakeMonitor{},
		Registry: handoffTestRegistry(),
		Now:      time.Now,
	})

	refreshed, err := l.refreshStaleCleanWorktree("stale-wt")
	if err != nil {
		t.Fatalf("refreshStaleCleanWorktree: %v", err)
	}
	if !refreshed {
		t.Fatal("expected stale clean worktree to be refreshed to main")
	}
	content, err := os.ReadFile(filepath.Join(projectDir, ".worktrees", "stale-wt", "README.md"))
	if err != nil {
		t.Fatalf("read refreshed file: %v", err)
	}
	if string(content) != "v2\n" {
		t.Fatalf("refreshed worktree README = %q, want v2", string(content))
	}
}

func TestPRLanding2x2MatrixSupervisedAndAuto(t *testing.T) {
	for _, runMode := range []string{"supervised", "auto"} {
		t.Run(runMode+"+pr", func(t *testing.T) {
			projectDir := t.TempDir()
			runtimeDir := filepath.Join(projectDir, ".noodle")
			if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
				t.Fatalf("mkdir runtime: %v", err)
			}

			cfg := config.DefaultConfig()
			cfg.Mode = runMode
			cfg.Worktree.Landing = "pr"
			cfg.Worktree.Base = "origin/main"
			cfg.Adapters = map[string]config.AdapterConfig{
				"backlog": {
					Skill: "backlog",
					Scripts: map[string]string{
						"review": "adapters/backlog-review",
						"done":   "adapters/backlog-done",
					},
				},
			}

			wt := &fakeWorktree{
				hasUnmergedCommits: map[string]bool{"joi-10-0-execute": true},
				prURL:              "https://github.com/JoinedAI/app/pull/42",
			}
			rt := newMockRuntime()
			adapterRunner := &fakeAdapterRunner{}
			l := New(projectDir, "noodle", cfg, Dependencies{
				Runtimes: map[string]loopruntime.Runtime{"process": rt},
				Worktree: wt,
				Adapter:  adapterRunner,
				Mise:     &fakeMise{},
				Monitor:  fakeMonitor{},
				Registry: handoffTestRegistry(),
				Now:      time.Now,
			})
			l.mergeQueue = nil

			order := Order{
				ID:     "JOI-10",
				Title:  "Clean up helper",
				Status: OrderStatusActive,
				Stages: []Stage{
					{TaskKey: "execute", Skill: "execute", Provider: "claude", Model: "claude-opus-5-6", Status: StageStatusPending},
					{TaskKey: "quality", Skill: "quality", Provider: "codex", Model: "gpt-6.3-astra", Status: StageStatusPending},
				},
			}
			writeTestOrders(t, runtimeDir, OrdersFile{Orders: []Order{order}})
			l.syncCanonicalOrderFromLegacy(order)

			// Stage 0 (execute) completes -> defers to quality in both supervised and auto.
			if err := l.spawnCook(context.Background(), dispatchCandidate{OrderID: "JOI-10", StageIndex: 0, Stage: order.Stages[0]}, order, spawnOptions{}); err != nil {
				t.Fatalf("spawn execute: %v", err)
			}
			execCook := l.cooks.activeCooksByOrder["JOI-10"]
			delete(l.cooks.activeCooksByOrder, "JOI-10")
			if err := l.handleCompletion(context.Background(), execCook, StageResultCompleted, "completed"); err != nil {
				t.Fatalf("complete execute: %v", err)
			}
			if len(wt.prLanded) != 0 {
				t.Fatalf("PR opened before quality stage: %#v", wt.prLanded)
			}

			// Stage 1 (quality) runs on execute's worktree and completes cleanly.
			if err := l.spawnCook(context.Background(), dispatchCandidate{OrderID: "JOI-10", StageIndex: 1, Stage: order.Stages[1]}, order, spawnOptions{}); err != nil {
				t.Fatalf("spawn quality: %v", err)
			}
			qualCook := l.cooks.activeCooksByOrder["JOI-10"]
			delete(l.cooks.activeCooksByOrder, "JOI-10")
			if err := l.handleCompletion(context.Background(), qualCook, StageResultCompleted, "completed"); err != nil {
				t.Fatalf("complete quality: %v", err)
			}

			if runMode == "supervised" {
				// supervised + pr: opens an unmerged PR directly, parks it in /reviews
				// as review_kind="pr" so humans can inspect & merge from Noodle or GitHub,
				// posts PR URL via review hook, and keeps Linear open until merged.
				if len(wt.prLanded) != 1 || wt.prLanded[0].AutoMerge {
					t.Fatalf("supervised+pr prLanded = %#v, want 1 PR with AutoMerge=false", wt.prLanded)
				}
				prReview, ok := l.cooks.pendingReview["JOI-10"]
				if !ok || prReview.reviewKind != "pr" || prReview.prURL != "https://github.com/JoinedAI/app/pull/42" || prReview.prNumber != 42 || prReview.prBranch != "noodle/joi-10" {
					t.Fatalf("supervised+pr pendingReview = %#v, want PR-backed review #42", prReview)
				}
				if len(adapterRunner.doneCalls) != 0 {
					t.Fatalf("supervised+pr must not close Linear before human merges PR: %#v", adapterRunner.doneCalls)
				}
				foundPRComment := false
				for _, call := range adapterRunner.reviewCalls {
					if call == "JOI-10 Opened PR: https://github.com/JoinedAI/app/pull/42" {
						foundPRComment = true
					}
				}
				if !foundPRComment {
					t.Fatalf("expected review hook with PR URL, got %#v", adapterRunner.reviewCalls)
				}
				// Clicking Merge PR in /reviews merges on GitHub, clears /reviews, and closes Linear.
				if err := l.controlMerge("JOI-10"); err != nil {
					t.Fatalf("controlMerge PR: %v", err)
				}
				if !slices.Equal(wt.prMerged, []string{"https://github.com/JoinedAI/app/pull/42"}) {
					t.Fatalf("prMerged = %#v, want [pull/42]", wt.prMerged)
				}
				if len(l.cooks.pendingReview) != 0 {
					t.Fatalf("pendingReview should clear after PR merge: %#v", l.cooks.pendingReview)
				}
				if !slices.Equal(adapterRunner.doneCalls, []string{"JOI-10"}) {
					t.Fatalf("doneCalls after Merge PR = %#v, want [JOI-10]", adapterRunner.doneCalls)
				}
			} else {
				// auto + pr: opens PR AND auto-merges on GitHub, then closes Linear via backlog-done.
				if len(wt.prLanded) != 1 || !wt.prLanded[0].AutoMerge {
					t.Fatalf("auto+pr prLanded = %#v, want 1 PR with AutoMerge=true", wt.prLanded)
				}
				if len(l.cooks.pendingReview) != 0 {
					t.Fatalf("auto+pr should not park review on clean auto-merge: %#v", l.cooks.pendingReview)
				}
				if !slices.Equal(adapterRunner.doneCalls, []string{"JOI-10"}) {
					t.Fatalf("auto+pr doneCalls = %#v, want [JOI-10]", adapterRunner.doneCalls)
				}
			}
			if len(wt.merged) != 0 {
				t.Fatalf("local Merge called in PR mode: %#v", wt.merged)
			}
		})
	}
}

func TestPRReviewReconcilesExternalGitHubMergeAndClose(t *testing.T) {
	for _, remoteState := range []string{worktree.PRStateMerged, worktree.PRStateClosed} {
		t.Run(remoteState, func(t *testing.T) {
			projectDir := t.TempDir()
			runtimeDir := filepath.Join(projectDir, ".noodle")
			if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
				t.Fatalf("mkdir runtime: %v", err)
			}
			cfg := config.DefaultConfig()
			cfg.Mode = "supervised"
			cfg.Worktree.Landing = "pr"
			cfg.Adapters = map[string]config.AdapterConfig{
				"backlog": {Skill: "backlog", Scripts: map[string]string{"done": "adapters/backlog-done"}},
			}
			prURL := "https://github.com/JoinedAI/app/pull/99"
			wt := &fakeWorktree{
				prStatusByURL: map[string]string{prURL: remoteState},
			}
			adapterRunner := &fakeAdapterRunner{}
			l := New(projectDir, "noodle", cfg, Dependencies{
				Runtimes: map[string]loopruntime.Runtime{"process": newMockRuntime()},
				Worktree: wt,
				Adapter:  adapterRunner,
				Mise:     &fakeMise{},
				Monitor:  fakeMonitor{},
				Registry: handoffTestRegistry(),
				Now:      time.Now,
			})
			order := testOrder("JOI-12", "quality", "quality", "codex", "gpt-6.3-astra")
			writeTestOrders(t, runtimeDir, OrdersFile{Orders: []Order{order}})
			l.syncCanonicalOrderFromLegacy(order)
			cook := &cookHandle{
				cookIdentity: cookIdentity{orderID: "JOI-12", stageIndex: 0, stage: order.Stages[0]},
				session:      &mockSession{id: "sess-pr", status: "completed", done: make(chan struct{})},
			}
			if err := l.parkPRPendingReview(cook, prURL, "noodle/joi-12", "Accepted"); err != nil {
				t.Fatalf("parkPRPendingReview: %v", err)
			}
			if err := l.reconcilePendingPRReviews(context.Background()); err != nil {
				t.Fatalf("reconcilePendingPRReviews: %v", err)
			}
			if len(l.cooks.pendingReview) != 0 {
				t.Fatalf("expected PR review cleared after %s, got %#v", remoteState, l.cooks.pendingReview)
			}
			if remoteState == worktree.PRStateMerged {
				if !slices.Equal(adapterRunner.doneCalls, []string{"JOI-12"}) {
					t.Fatalf("expected backlog-done on external merge, got %#v", adapterRunner.doneCalls)
				}
			} else if len(adapterRunner.doneCalls) != 0 {
				t.Fatalf("expected no backlog-done on external close, got %#v", adapterRunner.doneCalls)
			}
		})
	}
}

func TestLinearIssueMagicLine(t *testing.T) {
	cases := []struct {
		orderID  string
		planOnly bool
		want     string
	}{
		{"JOI-11", false, "Closes JOI-11"},
		{"joi-11", false, "Closes JOI-11"},
		{"JOI-3", true, "Refs JOI-3"},
		{"JOI-3-phase-1", false, "Part of JOI-3"},
		{"infra-cleanup", false, "Order: `infra-cleanup`"},
	}
	for _, tc := range cases {
		if got := linearIssueMagicLine(tc.orderID, tc.planOnly); got != tc.want {
			t.Fatalf("linearIssueMagicLine(%q, %v) = %q, want %q", tc.orderID, tc.planOnly, got, tc.want)
		}
	}
}
