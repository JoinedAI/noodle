package inspect

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/poteto/noodle/internal/snapshot"
)

func TestLoadReportFromDiskDetectsProblemsAndSessions(t *testing.T) {
	runtimeDir := t.TempDir()
	sessionDir := filepath.Join(runtimeDir, "sessions", "joi-2-0-execute-abc")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatalf("mkdir session: %v", err)
	}

	writeFile(t, filepath.Join(runtimeDir, "status.json"), `{"active":["JOI-2"],"loop_state":"running","mode":"supervised","max_concurrency":3}`)
	writeFile(t, filepath.Join(runtimeDir, "orders.json"), `{"orders":[{"id":"JOI-2","title":"Audit worlds","status":"active","stages":[{"task_key":"execute","provider":"claude","model":"claude-opus-5-6","status":"active"}]}]}`)
	writeFile(t, filepath.Join(runtimeDir, "pending-review.json"), `{"items":[{"order_id":"JOI-2","stage_index":0,"task_key":"execute","worktree_name":"joi-2-0-execute","session_id":"joi-2-0-execute-abc","reason":"supervised mode requires merge approval"}]}`)
	writeFile(t, filepath.Join(runtimeDir, "loop-events.ndjson"), `{"seq":1,"type":"sync.degraded","at":"2026-12-30T15:00:00Z","payload":{"reason":"HTTP 429 rate limited"}}`+"\n")

	writeFile(t, filepath.Join(sessionDir, "meta.json"), `{"session_id":"joi-2-0-execute-abc","status":"exited","provider":"claude","model":"claude-opus-5-6","total_cost_usd":1.5,"duration_seconds":120}`)
	writeFile(t, filepath.Join(sessionDir, "spawn.json"), `{"session_id":"joi-2-0-execute-abc","display_name":"robust-turnip","skill":"execute","worktree_path":"/tmp/wt/joi-2-0-execute","title":"Audit worlds"}`)
	writeFile(t, filepath.Join(sessionDir, "canonical.ndjson"), strings.Join([]string{
		`{"provider":"claude","type":"init","message":"session started","timestamp":"2026-12-30T15:18:12Z"}`,
		`{"type":"error","message":"canonical routing failed: provider unresolved for line type \"tool_progress\"","timestamp":"2026-12-30T15:22:12Z"}`,
		`{"provider":"claude","type":"result","message":"turn complete","timestamp":"2026-12-30T15:26:15Z","cost_usd":1.5}`,
	}, "\n")+"\n")
	writeFile(t, filepath.Join(sessionDir, "raw.ndjson"), strings.Join([]string{
		`{"type":"system","subtype":"init"}`,
		`{"type":"assistant","message":{}}`,
		`{"type":"tool_progress","tool_name":"Bash"}`,
	}, "\n")+"\n")
	writeFile(t, filepath.Join(sessionDir, "stderr.log"), "warning: deprecated flag\n")

	report, err := LoadReport(context.Background(), Options{RuntimeDir: runtimeDir})
	if err != nil {
		t.Fatalf("LoadReport: %v", err)
	}
	if report.Source != "disk" {
		t.Fatalf("source = %q, want disk", report.Source)
	}
	if report.LoopState != "running" || report.Mode != "supervised" {
		t.Fatalf("loop=%q mode=%q", report.LoopState, report.Mode)
	}
	if len(report.Orders) != 1 || report.Orders[0].ID != "JOI-2" {
		t.Fatalf("orders = %#v", report.Orders)
	}
	if len(report.PendingReviews) != 1 || report.PendingReviews[0].SessionID != "joi-2-0-execute-abc" {
		t.Fatalf("pending reviews = %#v", report.PendingReviews)
	}

	kinds := map[string]bool{}
	for _, p := range report.Problems {
		kinds[p.Kind] = true
	}
	for _, want := range []string{"loop_event", "routing_error", "stderr"} {
		if !kinds[want] {
			t.Errorf("missing problem kind %q in %#v", want, report.Problems)
		}
	}

	formatted := FormatReport(report, false)
	if !strings.Contains(formatted, "PROBLEMS (3)") || !strings.Contains(formatted, "JOI-2") {
		t.Errorf("unexpected formatted output:\n%s", formatted)
	}

	// Inspect single session by display name and prefix.
	sess, err := LoadSession(runtimeDir, "robust-turnip", 10, false)
	if err != nil {
		t.Fatalf("LoadSession by display name: %v", err)
	}
	if sess.SessionID != "joi-2-0-execute-abc" {
		t.Fatalf("session id = %q", sess.SessionID)
	}
	if sess.RawLineTypes["tool_progress"] != 1 || sess.RawLineTypes["assistant"] != 1 {
		t.Fatalf("raw line types = %#v", sess.RawLineTypes)
	}
	if len(sess.Errors) != 1 || sess.StderrBytes == 0 {
		t.Fatalf("errors=%d stderr=%d", len(sess.Errors), sess.StderrBytes)
	}
	if _, err := LoadSession(runtimeDir, "joi-2-0-exec", 10, true); err != nil {
		t.Fatalf("LoadSession by prefix: %v", err)
	}
}

func TestLoadReportPrefersLiveServerAndFingerprintChanges(t *testing.T) {
	runtimeDir := t.TempDir()
	now := time.Date(2026, 12, 30, 15, 30, 0, 0, time.UTC)

	snap := snapshot.Snapshot{
		UpdatedAt:      now,
		LoopState:      snapshot.LoopStateRunning,
		Mode:           "supervised",
		MaxConcurrency: 3,
		TotalCostUSD:   2.34,
		Active: []snapshot.Session{
			{
				ID:            "cook-1",
				DisplayName:   "robust-turnip",
				Status:        "running",
				Provider:      "claude",
				Model:         "claude-opus-5-6",
				CurrentAction: "Bash cargo test",
			},
		},
		Orders: []snapshot.Order{
			{
				ID:     "JOI-2",
				Title:  "Audit worlds",
				Status: "active",
				Stages: []snapshot.Stage{
					{TaskKey: "execute", Status: "running", SessionID: "cook-1"},
				},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/snapshot" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(snap)
	}))
	defer srv.Close()

	r1, err := LoadReport(context.Background(), Options{
		RuntimeDir: runtimeDir,
		ServerURL:  srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("LoadReport live: %v", err)
	}
	if r1.Source != "live" || len(r1.ActiveSessions) != 1 {
		t.Fatalf("live report = %#v", r1)
	}

	fp1 := Fingerprint(r1)
	fp2 := Fingerprint(r1)
	if fp1 != fp2 {
		t.Fatalf("fingerprint not deterministic: %s != %s", fp1, fp2)
	}

	// Transient canonical_error probes (e.g. rg exit 1) must not trigger --wait wakeups.
	rWithCanonicalErr := r1
	rWithCanonicalErr.Problems = append([]Problem(nil), r1.Problems...)
	rWithCanonicalErr.Problems = append(rWithCanonicalErr.Problems, Problem{
		Severity:  "error",
		Kind:      "canonical_error",
		SessionID: "cook-1",
		Message:   "command failed (exit 1): rg missing",
	})
	if Fingerprint(rWithCanonicalErr) != fp1 {
		t.Fatal("fingerprint changed on transient canonical_error problem")
	}

	// Real routing errors must still trigger --wait wakeups.
	rWithRoutingErr := r1
	rWithRoutingErr.Problems = append([]Problem(nil), r1.Problems...)
	rWithRoutingErr.Problems = append(rWithRoutingErr.Problems, Problem{
		Severity:  "error",
		Kind:      "routing_error",
		SessionID: "cook-1",
		Message:   "canonical routing failed",
	})
	if Fingerprint(rWithRoutingErr) == fp1 {
		t.Fatal("fingerprint did not change after routing_error problem")
	}

	r1.Orders[0].Stages[0].Status = "review"
	if Fingerprint(r1) == fp1 {
		t.Fatal("fingerprint did not change after stage status transition")
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
