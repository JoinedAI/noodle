package inspect

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/poteto/noodle/parse"
)

type diskSessionMeta struct {
	SessionID       string    `json:"session_id"`
	Status          string    `json:"status"`
	Runtime         string    `json:"runtime"`
	Provider        string    `json:"provider"`
	Model           string    `json:"model"`
	TotalCostUSD    float64   `json:"total_cost_usd"`
	DurationSeconds int64     `json:"duration_seconds"`
	LastActivity    time.Time `json:"last_activity"`
	CurrentAction   string    `json:"current_action"`
}

type diskSessionSpawn struct {
	SessionID    string `json:"session_id"`
	DisplayName  string `json:"display_name"`
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	Runtime      string `json:"runtime"`
	Skill        string `json:"skill"`
	WorktreePath string `json:"worktree_path"`
	Title        string `json:"title"`
}

type sessionEntry struct {
	id      string
	path    string
	modTime time.Time
}

func listSessionDirs(runtimeDir string, limit int) []sessionEntry {
	entries, err := os.ReadDir(filepath.Join(runtimeDir, "sessions"))
	if err != nil {
		return nil
	}
	list := make([]sessionEntry, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		fullPath := filepath.Join(runtimeDir, "sessions", entry.Name())
		modTime := sessionModTime(fullPath, entry)
		list = append(list, sessionEntry{
			id:      entry.Name(),
			path:    fullPath,
			modTime: modTime,
		})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].modTime.Equal(list[j].modTime) {
			return list[i].id > list[j].id
		}
		return list[i].modTime.After(list[j].modTime)
	})
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	return list
}

func sessionModTime(sessionDir string, entry os.DirEntry) time.Time {
	for _, name := range []string{"canonical.ndjson", "meta.json", "spawn.json"} {
		if info, err := os.Stat(filepath.Join(sessionDir, name)); err == nil {
			return info.ModTime()
		}
	}
	if info, err := entry.Info(); err == nil {
		return info.ModTime()
	}
	return time.Time{}
}

func readDiskSessionSummary(entry sessionEntry) SessionSummary {
	meta, spawn := readMetaAndSpawn(entry.path)
	status := strings.ToLower(strings.TrimSpace(meta.Status))
	if status == "" {
		status = "unknown"
	}
	provider := firstNonEmpty(meta.Provider, spawn.Provider)
	model := firstNonEmpty(meta.Model, spawn.Model)
	worktreeName := ""
	if spawn.WorktreePath != "" {
		worktreeName = filepath.Base(spawn.WorktreePath)
	}
	return SessionSummary{
		ID:              entry.id,
		DisplayName:     spawn.DisplayName,
		Status:          status,
		Provider:        provider,
		Model:           model,
		TaskKey:         spawn.Skill,
		WorktreeName:    worktreeName,
		TotalCostUSD:    meta.TotalCostUSD,
		DurationSeconds: meta.DurationSeconds,
		LastActivity:    meta.LastActivity,
		CurrentAction:   meta.CurrentAction,
	}
}

func readMetaAndSpawn(sessionDir string) (diskSessionMeta, diskSessionSpawn) {
	var meta diskSessionMeta
	if data, err := os.ReadFile(filepath.Join(sessionDir, "meta.json")); err == nil {
		_ = json.Unmarshal(data, &meta)
	}
	var spawn diskSessionSpawn
	if data, err := os.ReadFile(filepath.Join(sessionDir, "spawn.json")); err == nil {
		_ = json.Unmarshal(data, &spawn)
	}
	return meta, spawn
}

func scanDiskDiagnostics(report *Report, runtimeDir string, maxSessions int) {
	if runtimeDir == "" {
		return
	}

	report.Problems = append(report.Problems, scanLoopEvents(filepath.Join(runtimeDir, "loop-events.ndjson"))...)

	errCounts := map[string]int{}
	stderrSizes := map[string]int64{}

	for _, entry := range listSessionDirs(runtimeDir, maxSessions) {
		errs, _, _ := readCanonicalEvents(filepath.Join(entry.path, "canonical.ndjson"), 0)
		for _, ev := range errs {
			kind := "canonical_error"
			if strings.Contains(ev.Message, "canonical routing failed") {
				kind = "routing_error"
			}
			report.Problems = append(report.Problems, Problem{
				Severity:  "error",
				Kind:      kind,
				SessionID: entry.id,
				At:        ev.Timestamp,
				Message:   ev.Message,
			})
		}
		errCounts[entry.id] = len(errs)

		size, tail := readStderrTail(filepath.Join(entry.path, "stderr.log"))
		stderrSizes[entry.id] = size
		if size > 0 && !isBenignStderr(tail) {
			report.Problems = append(report.Problems, Problem{
				Severity:  "error",
				Kind:      "stderr",
				SessionID: entry.id,
				Message:   fmt.Sprintf("stderr.log has %d bytes: %s", size, singleLine(tail, 200)),
			})
		}
	}

	for i := range report.ActiveSessions {
		id := report.ActiveSessions[i].ID
		report.ActiveSessions[i].ErrorCount = errCounts[id]
		report.ActiveSessions[i].StderrBytes = stderrSizes[id]
	}
	for i := range report.RecentSessions {
		id := report.RecentSessions[i].ID
		report.RecentSessions[i].ErrorCount = errCounts[id]
		report.RecentSessions[i].StderrBytes = stderrSizes[id]
	}
}

func scanLoopEvents(path string) []Problem {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var problems []Problem
	scanner := newLargeScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev struct {
			Type    string    `json:"type"`
			At      time.Time `json:"at"`
			Payload struct {
				OrderID string `json:"order_id"`
				Reason  string `json:"reason"`
			} `json:"payload"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "promotion.failed", "stage.failed", "order.dropped", "sync.degraded", "bootstrap.exhausted":
			msg := ev.Type
			if ev.Payload.Reason != "" {
				msg += ": " + ev.Payload.Reason
			}
			problems = append(problems, Problem{
				Severity: "error",
				Kind:     "loop_event",
				OrderID:  ev.Payload.OrderID,
				At:       ev.At,
				Message:  msg,
			})
		}
	}
	return problems
}

// LoadSession inspects one session by exact ID, unique ID prefix, or display name.
func LoadSession(runtimeDir, query string, tail int, errorsOnly bool) (SessionReport, error) {
	if tail <= 0 {
		tail = 30
	}
	entry, err := resolveSessionDir(runtimeDir, query)
	if err != nil {
		return SessionReport{}, err
	}

	meta, spawn := readMetaAndSpawn(entry.path)
	errs, recent, total := readCanonicalEvents(filepath.Join(entry.path, "canonical.ndjson"), tail)
	stderrBytes, stderrTail := readStderrTail(filepath.Join(entry.path, "stderr.log"))
	rawTypes := countRawLineTypes(filepath.Join(entry.path, "raw.ndjson"))

	if errorsOnly {
		recent = errs
	}

	return SessionReport{
		SessionID:       entry.id,
		DisplayName:     spawn.DisplayName,
		Status:          firstNonEmpty(strings.ToLower(strings.TrimSpace(meta.Status)), "unknown"),
		Provider:        firstNonEmpty(meta.Provider, spawn.Provider),
		Model:           firstNonEmpty(meta.Model, spawn.Model),
		Runtime:         firstNonEmpty(meta.Runtime, spawn.Runtime),
		Skill:           spawn.Skill,
		WorktreePath:    spawn.WorktreePath,
		Title:           spawn.Title,
		TotalCostUSD:    meta.TotalCostUSD,
		DurationSeconds: meta.DurationSeconds,
		LastActivity:    meta.LastActivity,
		CurrentAction:   meta.CurrentAction,
		StderrBytes:     stderrBytes,
		StderrTail:      stderrTail,
		RawLineTypes:    rawTypes,
		TotalEvents:     total,
		Errors:          errs,
		RecentEvents:    recent,
	}, nil
}

func resolveSessionDir(runtimeDir, query string) (sessionEntry, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return sessionEntry{}, fmt.Errorf("session query is empty")
	}
	sessions := listSessionDirs(runtimeDir, 0)
	var prefixMatches []sessionEntry
	var displayMatches []sessionEntry
	qLower := strings.ToLower(q)

	for _, entry := range sessions {
		if entry.id == q {
			return entry, nil
		}
		if strings.HasPrefix(strings.ToLower(entry.id), qLower) {
			prefixMatches = append(prefixMatches, entry)
		}
		_, spawn := readMetaAndSpawn(entry.path)
		if strings.EqualFold(strings.TrimSpace(spawn.DisplayName), q) {
			displayMatches = append(displayMatches, entry)
		}
	}
	if len(displayMatches) == 1 {
		return displayMatches[0], nil
	}
	if len(prefixMatches) == 1 {
		return prefixMatches[0], nil
	}
	if len(prefixMatches) > 1 {
		return sessionEntry{}, fmt.Errorf("ambiguous session prefix %q matched %d sessions", q, len(prefixMatches))
	}
	return sessionEntry{}, fmt.Errorf("session %q not found", q)
}

func readCanonicalEvents(path string, tail int) (errs []CanonicalEventLine, recent []CanonicalEventLine, total int) {
	errs = []CanonicalEventLine{}
	recent = []CanonicalEventLine{}

	f, err := os.Open(path)
	if err != nil {
		return errs, recent, 0
	}
	defer f.Close()

	scanner := newLargeScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev parse.CanonicalEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		total++
		item := CanonicalEventLine{
			Provider:  ev.Provider,
			Type:      string(ev.Type),
			Message:   ev.Message,
			Timestamp: ev.Timestamp,
			CostUSD:   ev.CostUSD,
			TokensIn:  ev.TokensIn,
			TokensOut: ev.TokensOut,
		}
		if ev.Type == parse.EventError {
			errs = append(errs, item)
		}
		if tail > 0 {
			recent = append(recent, item)
			if len(recent) > tail {
				recent = recent[1:]
			}
		}
	}
	return errs, recent, total
}

func countRawLineTypes(path string) map[string]int {
	counts := map[string]int{}
	f, err := os.Open(path)
	if err != nil {
		return counts
	}
	defer f.Close()

	scanner := newLargeScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] != '{' {
			continue
		}
		var probe struct {
			Type  string `json:"type"`
			Event string `json:"event"`
		}
		if json.Unmarshal([]byte(line), &probe) != nil {
			counts["<invalid-json>"]++
			continue
		}
		switch {
		case strings.TrimSpace(probe.Type) != "":
			counts[strings.TrimSpace(probe.Type)]++
		case strings.TrimSpace(probe.Event) != "":
			counts["event:"+strings.TrimSpace(probe.Event)]++
		default:
			counts["<missing-type>"]++
		}
	}
	return counts
}

func readStderrTail(path string) (int64, string) {
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		return 0, ""
	}
	f, err := os.Open(path)
	if err != nil {
		return info.Size(), ""
	}
	defer f.Close()

	if info.Size() > maxStderrTailBytes {
		_, _ = f.Seek(-maxStderrTailBytes, io.SeekEnd)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return info.Size(), ""
	}
	return info.Size(), strings.TrimSpace(string(data))
}

func newLargeScanner(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, 64*1024), maxScannerBytes)
	return s
}

func isBenignStderr(tail string) bool {
	trimmed := strings.TrimSpace(tail)
	return trimmed == "" || trimmed == "Reading prompt from stdin..."
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
