package inspect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/poteto/noodle/internal/orderx"
	"github.com/poteto/noodle/internal/snapshot"
	"github.com/poteto/noodle/internal/statusfile"
	"github.com/poteto/noodle/loop"
)

const (
	defaultMaxSessions = 25
	maxScannerBytes    = 64 << 20
	maxStderrTailBytes = 4096
)

// Options controls how LoadReport gathers runtime state and diagnostics.
type Options struct {
	RuntimeDir  string
	ServerURL   string
	HTTPClient  *http.Client
	MaxSessions int
}

// Report is a complete point-in-time health and progress snapshot of a Noodle run.
type Report struct {
	Source         string                 `json:"source"`
	ServerURL      string                 `json:"server_url,omitempty"`
	UpdatedAt      time.Time              `json:"updated_at"`
	LoopState      string                 `json:"loop_state"`
	Mode           string                 `json:"mode,omitempty"`
	Landing        string                 `json:"landing,omitempty"`
	MaxConcurrency int                    `json:"max_concurrency,omitempty"`
	TotalCostUSD   float64                `json:"total_cost_usd"`
	Warnings       []string               `json:"warnings"`
	ActionNeeded   []string               `json:"action_needed"`
	ActiveSessions []SessionSummary       `json:"active_sessions"`
	RecentSessions []SessionSummary       `json:"recent_sessions"`
	Orders         []OrderSummary         `json:"orders"`
	PendingReviews []PendingReviewSummary `json:"pending_reviews"`
	Problems       []Problem              `json:"problems"`
}

// SessionSummary captures compact session state enriched with disk error counts.
type SessionSummary struct {
	ID              string    `json:"id"`
	DisplayName     string    `json:"display_name,omitempty"`
	Status          string    `json:"status"`
	Provider        string    `json:"provider,omitempty"`
	Model           string    `json:"model,omitempty"`
	TaskKey         string    `json:"task_key,omitempty"`
	WorktreeName    string    `json:"worktree_name,omitempty"`
	TotalCostUSD    float64   `json:"total_cost_usd"`
	DurationSeconds int64     `json:"duration_seconds"`
	LastActivity    time.Time `json:"last_activity,omitempty"`
	CurrentAction   string    `json:"current_action,omitempty"`
	ErrorCount      int       `json:"error_count"`
	StderrBytes     int64     `json:"stderr_bytes"`
}

// OrderSummary describes one order and its stage pipeline.
type OrderSummary struct {
	ID     string         `json:"id"`
	Title  string         `json:"title,omitempty"`
	Status string         `json:"status"`
	Stages []StageSummary `json:"stages"`
}

// StageSummary describes one stage inside an order.
type StageSummary struct {
	Index     int    `json:"index"`
	TaskKey   string `json:"task_key,omitempty"`
	Skill     string `json:"skill,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	Status    string `json:"status"`
	SessionID string `json:"session_id,omitempty"`
}

// PendingReviewSummary describes a worktree or open PR awaiting approval.
type PendingReviewSummary struct {
	OrderID      string `json:"order_id"`
	StageIndex   int    `json:"stage_index"`
	TaskKey      string `json:"task_key,omitempty"`
	WorktreeName string `json:"worktree_name,omitempty"`
	WorktreePath string `json:"worktree_path,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	Reason       string `json:"reason,omitempty"`
	ReviewKind   string `json:"review_kind,omitempty"`
	PRURL        string `json:"pr_url,omitempty"`
	PRNumber     int    `json:"pr_number,omitempty"`
	PRBranch     string `json:"pr_branch,omitempty"`
}

// Problem captures any anomaly detected in warnings, loop events, canonical logs, or stderr.
type Problem struct {
	Severity  string    `json:"severity"`
	Kind      string    `json:"kind"`
	SessionID string    `json:"session_id,omitempty"`
	OrderID   string    `json:"order_id,omitempty"`
	At        time.Time `json:"at,omitempty"`
	Message   string    `json:"message"`
}

// CanonicalEventLine is a compact representation of one canonical.ndjson entry.
type CanonicalEventLine struct {
	Provider  string    `json:"provider,omitempty"`
	Type      string    `json:"type"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp,omitempty"`
	CostUSD   float64   `json:"cost_usd,omitempty"`
	TokensIn  int       `json:"tokens_in,omitempty"`
	TokensOut int       `json:"tokens_out,omitempty"`
}

// SessionReport is a deep inspection of one Noodle session directory.
type SessionReport struct {
	SessionID       string               `json:"session_id"`
	DisplayName     string               `json:"display_name,omitempty"`
	Status          string               `json:"status"`
	Provider        string               `json:"provider,omitempty"`
	Model           string               `json:"model,omitempty"`
	Runtime         string               `json:"runtime,omitempty"`
	Skill           string               `json:"skill,omitempty"`
	WorktreePath    string               `json:"worktree_path,omitempty"`
	Title           string               `json:"title,omitempty"`
	TotalCostUSD    float64              `json:"total_cost_usd"`
	DurationSeconds int64                `json:"duration_seconds"`
	LastActivity    time.Time            `json:"last_activity,omitempty"`
	CurrentAction   string               `json:"current_action,omitempty"`
	StderrBytes     int64                `json:"stderr_bytes"`
	StderrTail      string               `json:"stderr_tail,omitempty"`
	RawLineTypes    map[string]int       `json:"raw_line_types"`
	TotalEvents     int                  `json:"total_events"`
	Errors          []CanonicalEventLine `json:"errors"`
	RecentEvents    []CanonicalEventLine `json:"recent_events"`
}

// LoadReport builds a Report from the live Noodle HTTP API when reachable,
// falling back to .noodle/ files on disk, and enriches it with session/loop diagnostics.
func LoadReport(ctx context.Context, opts Options) (Report, error) {
	maxSessions := opts.MaxSessions
	if maxSessions <= 0 {
		maxSessions = defaultMaxSessions
	}

	report := Report{
		UpdatedAt:      time.Now().UTC(),
		Warnings:       []string{},
		ActionNeeded:   []string{},
		ActiveSessions: []SessionSummary{},
		RecentSessions: []SessionSummary{},
		Orders:         []OrderSummary{},
		PendingReviews: []PendingReviewSummary{},
		Problems:       []Problem{},
	}

	if snap, ok := fetchLiveSnapshot(ctx, opts.ServerURL, opts.HTTPClient); ok {
		populateFromSnapshot(&report, snap, opts.ServerURL)
	} else {
		if err := populateFromDisk(&report, opts.RuntimeDir, maxSessions); err != nil {
			return Report{}, err
		}
	}

	for _, w := range report.Warnings {
		report.Problems = append(report.Problems, Problem{
			Severity: "warn",
			Kind:     "warning",
			Message:  w,
		})
	}

	scanDiskDiagnostics(&report, opts.RuntimeDir, maxSessions)
	return report, nil
}

func fetchLiveSnapshot(ctx context.Context, serverURL string, client *http.Client) (snapshot.Snapshot, bool) {
	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if base == "" {
		return snapshot.Snapshot{}, false
	}
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/snapshot", nil)
	if err != nil {
		return snapshot.Snapshot{}, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return snapshot.Snapshot{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return snapshot.Snapshot{}, false
	}
	var snap snapshot.Snapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		return snapshot.Snapshot{}, false
	}
	return snap, true
}

func populateFromSnapshot(report *Report, snap snapshot.Snapshot, serverURL string) {
	report.Source = "live"
	report.ServerURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if !snap.UpdatedAt.IsZero() {
		report.UpdatedAt = snap.UpdatedAt
	}
	report.LoopState = snap.LoopState
	report.Mode = snap.Mode
	report.Landing = snap.Landing
	report.MaxConcurrency = snap.MaxConcurrency
	report.TotalCostUSD = snap.TotalCostUSD
	if len(snap.Warnings) > 0 {
		report.Warnings = append([]string(nil), snap.Warnings...)
	}
	if len(snap.ActionNeeded) > 0 {
		report.ActionNeeded = append([]string(nil), snap.ActionNeeded...)
	}
	for _, s := range snap.Active {
		report.ActiveSessions = append(report.ActiveSessions, sessionSummaryFromSnapshot(s))
	}
	for _, s := range snap.Recent {
		report.RecentSessions = append(report.RecentSessions, sessionSummaryFromSnapshot(s))
	}
	for _, o := range snap.Orders {
		stages := make([]StageSummary, 0, len(o.Stages))
		for i, st := range o.Stages {
			stages = append(stages, StageSummary{
				Index:     i,
				TaskKey:   st.TaskKey,
				Skill:     st.Skill,
				Provider:  st.Provider,
				Model:     st.Model,
				Status:    st.Status,
				SessionID: st.SessionID,
			})
		}
		report.Orders = append(report.Orders, OrderSummary{
			ID:     o.ID,
			Title:  o.Title,
			Status: o.Status,
			Stages: stages,
		})
	}
	for _, pr := range snap.PendingReviews {
		report.PendingReviews = append(report.PendingReviews, PendingReviewSummary{
			OrderID:      pr.OrderID,
			StageIndex:   pr.StageIndex,
			TaskKey:      pr.TaskKey,
			WorktreeName: pr.WorktreeName,
			WorktreePath: pr.WorktreePath,
			SessionID:    pr.SessionID,
			Reason:       pr.Reason,
			ReviewKind:   pr.ReviewKind,
			PRURL:        pr.PRURL,
			PRNumber:     pr.PRNumber,
			PRBranch:     pr.PRBranch,
		})
	}
}

func sessionSummaryFromSnapshot(s snapshot.Session) SessionSummary {
	return SessionSummary{
		ID:              s.ID,
		DisplayName:     s.DisplayName,
		Status:          s.Status,
		Provider:        s.Provider,
		Model:           s.Model,
		TaskKey:         s.TaskKey,
		WorktreeName:    s.WorktreeName,
		TotalCostUSD:    s.TotalCostUSD,
		DurationSeconds: s.DurationSeconds,
		LastActivity:    s.LastActivity,
		CurrentAction:   s.CurrentAction,
	}
}

func populateFromDisk(report *Report, runtimeDir string, maxSessions int) error {
	report.Source = "disk"
	if _, err := os.Stat(runtimeDir); err != nil {
		if os.IsNotExist(err) {
			report.LoopState = "stopped"
			return nil
		}
		return fmt.Errorf("stat runtime directory %s: %w", runtimeDir, err)
	}

	if st, err := statusfile.Read(filepath.Join(runtimeDir, "status.json")); err == nil {
		report.LoopState = snapshot.NormalizeLoopState(st.LoopState)
		report.Mode = st.Mode
		report.MaxConcurrency = st.MaxConcurrency
	}
	if report.LoopState == "" {
		report.LoopState = "stopped"
	}

	if ordersFile, err := orderx.ReadOrders(filepath.Join(runtimeDir, "orders.json")); err == nil {
		if len(ordersFile.ActionNeeded) > 0 {
			report.ActionNeeded = append([]string(nil), ordersFile.ActionNeeded...)
		}
		for _, o := range ordersFile.Orders {
			stages := make([]StageSummary, 0, len(o.Stages))
			for i, st := range o.Stages {
				stages = append(stages, StageSummary{
					Index:    i,
					TaskKey:  st.TaskKey,
					Skill:    st.Skill,
					Provider: st.Provider,
					Model:    st.Model,
					Status:   string(st.Status),
				})
			}
			report.Orders = append(report.Orders, OrderSummary{
				ID:     o.ID,
				Title:  o.Title,
				Status: string(o.Status),
				Stages: stages,
			})
		}
	}

	if data, err := os.ReadFile(filepath.Join(runtimeDir, "pending-review.json")); err == nil {
		var pr struct {
			Items []loop.PendingReviewItem `json:"items"`
		}
		if json.Unmarshal(data, &pr) == nil {
			for _, item := range pr.Items {
				report.PendingReviews = append(report.PendingReviews, PendingReviewSummary{
					OrderID:      item.OrderID,
					StageIndex:   item.StageIndex,
					TaskKey:      item.TaskKey,
					WorktreeName: item.WorktreeName,
					WorktreePath: item.WorktreePath,
					SessionID:    item.SessionID,
					Reason:       item.Reason,
					ReviewKind:   item.ReviewKind,
					PRURL:        item.PRURL,
					PRNumber:     item.PRNumber,
					PRBranch:     item.PRBranch,
				})
			}
		}
	}

	sessions := listSessionDirs(runtimeDir, maxSessions)
	for _, dir := range sessions {
		summary := readDiskSessionSummary(dir)
		report.TotalCostUSD += summary.TotalCostUSD
		if summary.Status == "running" {
			report.ActiveSessions = append(report.ActiveSessions, summary)
		} else {
			report.RecentSessions = append(report.RecentSessions, summary)
		}
	}
	return nil
}

// Fingerprint computes a deterministic digest of meaningful run state for --watch/--wait.
func Fingerprint(r Report) string {
	h := sha256.New()
	write := func(s string) { _, _ = io.WriteString(h, s+"\n") }

	write("source=" + r.Source)
	write("loop=" + r.LoopState)
	write("mode=" + r.Mode)
	for _, s := range r.ActiveSessions {
		write("active=" + s.ID + ":" + s.Status)
	}
	for _, o := range r.Orders {
		write("order=" + o.ID + ":" + o.Status)
		for _, st := range o.Stages {
			write(fmt.Sprintf("stage=%s:%d:%s:%s", o.ID, st.Index, st.Status, st.SessionID))
		}
	}
	for _, pr := range r.PendingReviews {
		write(fmt.Sprintf("review=%s:%d:%s:%s:%s", pr.OrderID, pr.StageIndex, pr.SessionID, pr.ReviewKind, pr.PRURL))
	}
	for _, p := range r.Problems {
		// Exploratory shell probes (e.g. rg/ls returning exit code 1) emit
		// canonical_error entries during healthy runs; exclude them so --wait
		// wakes only on lifecycle, review, routing, loop-event, or stderr transitions.
		if p.Kind == "canonical_error" {
			continue
		}
		write("problem=" + p.Kind + ":" + p.SessionID + ":" + p.OrderID + ":" + p.Message)
	}
	return hex.EncodeToString(h.Sum(nil))
}
