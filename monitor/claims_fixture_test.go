package monitor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/poteto/noodle/internal/testutil/fixturedir"
)

func TestClaimsDirectoryFixtures(t *testing.T) {
	fixturedir.AssertValidFixtureRoot(t, "testdata")
	inventory := fixturedir.LoadInventory(t, "testdata")
	for _, fixtureCase := range inventory.Cases {
		if !strings.HasPrefix(fixtureCase.Name, "claims") {
			continue
		}
		fixtureCase := fixtureCase
		t.Run(fixtureCase.Name, func(t *testing.T) {
			runtimeDir := t.TempDir()
			sessionID := "cook-a"
			sessionPath := filepath.Join(runtimeDir, "sessions", sessionID)
			if err := os.MkdirAll(sessionPath, 0o755); err != nil {
				t.Fatalf("mkdir session path: %v", err)
			}
			state := fixtureCase.States[0]

			input := strings.Join(fixturedir.NonEmptyLines(t, state.MustReadFile(t, "input.ndjson"), "input.ndjson"), "\n") + "\n"
			if err := os.WriteFile(filepath.Join(sessionPath, "canonical.ndjson"), []byte(input), 0o644); err != nil {
				t.Fatalf("write canonical fixture: %v", err)
			}

			reader := NewCanonicalClaimsReader(runtimeDir)
			actual, err := reader.ReadSession(sessionID)
			if err != nil {
				t.Fatalf("read fixture claims: %v", err)
			}

			expectedRaw := fixturedir.MustSection(t, fixtureCase, "Expected Claims")
			var expected SessionClaims
			if err := json.Unmarshal([]byte(expectedRaw), &expected); err != nil {
				t.Fatalf("parse expected claims: %v", err)
			}

			if !reflect.DeepEqual(actual, expected) {
				t.Fatalf("claims mismatch\nactual:   %#v\nexpected: %#v", actual, expected)
			}
		})
	}
}

func TestReadSessionMissingFile(t *testing.T) {
	reader := NewCanonicalClaimsReader(t.TempDir())
	claims, err := reader.ReadSession("cook-a")
	if err != nil {
		t.Fatalf("read missing session: %v", err)
	}
	if claims.HasEvents {
		t.Fatal("claims should report no events for missing file")
	}
	if claims.SessionID != "cook-a" {
		t.Fatalf("session ID = %q", claims.SessionID)
	}
	if !claims.LastEventAt.IsZero() || !claims.FirstEventAt.IsZero() {
		t.Fatal("event timestamps should be zero for missing file")
	}
}

func TestReadSessionUsesSpawnMetadataForModel(t *testing.T) {
	runtimeDir := t.TempDir()
	sessionID := "cook-a"
	sessionPath := filepath.Join(runtimeDir, "sessions", sessionID)
	if err := os.MkdirAll(sessionPath, 0o755); err != nil {
		t.Fatalf("mkdir session path: %v", err)
	}

	canonical := `{"provider":"claude","type":"init","message":"started","timestamp":"2026-02-22T15:00:00Z"}`
	if err := os.WriteFile(filepath.Join(sessionPath, "canonical.ndjson"), []byte(canonical+"\n"), 0o644); err != nil {
		t.Fatalf("write canonical events: %v", err)
	}
	spawn := `{"runtime":"sprites","provider":"claude","model":"claude-opus-4-6"}`
	if err := os.WriteFile(filepath.Join(sessionPath, "spawn.json"), []byte(spawn), 0o644); err != nil {
		t.Fatalf("write spawn metadata: %v", err)
	}

	reader := NewCanonicalClaimsReader(runtimeDir)
	claims, err := reader.ReadSession(sessionID)
	if err != nil {
		t.Fatalf("read session claims: %v", err)
	}
	if claims.Provider != "claude" {
		t.Fatalf("provider = %q", claims.Provider)
	}
	if claims.Runtime != "sprites" {
		t.Fatalf("runtime = %q", claims.Runtime)
	}
	if claims.Model != "claude-opus-4-6" {
		t.Fatalf("model = %q", claims.Model)
	}
}

func TestReadSessionIgnoresMalformedSpawnMetadata(t *testing.T) {
	runtimeDir := t.TempDir()
	sessionID := "cook-a"
	sessionPath := filepath.Join(runtimeDir, "sessions", sessionID)
	if err := os.MkdirAll(sessionPath, 0o755); err != nil {
		t.Fatalf("mkdir session path: %v", err)
	}

	canonical := `{"provider":"codex","type":"action","message":"run tests","timestamp":"2026-02-22T15:00:00Z"}`
	if err := os.WriteFile(filepath.Join(sessionPath, "canonical.ndjson"), []byte(canonical+"\n"), 0o644); err != nil {
		t.Fatalf("write canonical events: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sessionPath, "spawn.json"), []byte("{bad-json"), 0o644); err != nil {
		t.Fatalf("write malformed spawn metadata: %v", err)
	}

	reader := NewCanonicalClaimsReader(runtimeDir)
	claims, err := reader.ReadSession(sessionID)
	if err != nil {
		t.Fatalf("read session claims: %v", err)
	}
	if claims.Provider != "codex" {
		t.Fatalf("provider = %q", claims.Provider)
	}
	if claims.Model != "" {
		t.Fatalf("model = %q", claims.Model)
	}
}

func TestReadSessionResultMarksCompleted(t *testing.T) {
	runtimeDir := t.TempDir()
	sessionID := "cook-a"
	sessionPath := filepath.Join(runtimeDir, "sessions", sessionID)
	if err := os.MkdirAll(sessionPath, 0o755); err != nil {
		t.Fatalf("mkdir session path: %v", err)
	}

	canonical := strings.Join([]string{
		`{"provider":"claude","type":"init","message":"started","timestamp":"2026-02-22T15:00:00Z"}`,
		`{"provider":"claude","type":"result","message":"turn complete","timestamp":"2026-02-22T15:00:01Z","cost_usd":0.10,"tokens_in":100,"tokens_out":250}`,
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(sessionPath, "canonical.ndjson"), []byte(canonical), 0o644); err != nil {
		t.Fatalf("write canonical events: %v", err)
	}

	reader := NewCanonicalClaimsReader(runtimeDir)
	claims, err := reader.ReadSession(sessionID)
	if err != nil {
		t.Fatalf("read session claims: %v", err)
	}
	if !claims.Completed {
		t.Fatal("expected completed=true when result event is present")
	}
	if claims.Failed {
		t.Fatal("expected failed=false when no error event is present")
	}
}

func TestReadSessionErrorDoesNotMarkFailed(t *testing.T) {
	runtimeDir := t.TempDir()
	sessionID := "cook-a"
	sessionPath := filepath.Join(runtimeDir, "sessions", sessionID)
	if err := os.MkdirAll(sessionPath, 0o755); err != nil {
		t.Fatalf("mkdir session path: %v", err)
	}

	canonical := strings.Join([]string{
		`{"provider":"claude","type":"init","message":"started","timestamp":"2026-02-22T15:00:00Z"}`,
		`{"provider":"claude","type":"error","message":"boom","timestamp":"2026-02-22T15:00:01Z"}`,
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(sessionPath, "canonical.ndjson"), []byte(canonical), 0o644); err != nil {
		t.Fatalf("write canonical events: %v", err)
	}

	reader := NewCanonicalClaimsReader(runtimeDir)
	claims, err := reader.ReadSession(sessionID)
	if err != nil {
		t.Fatalf("read session claims: %v", err)
	}
	if claims.Failed {
		t.Fatal("error events are transient; failed should not be set")
	}
	if claims.Completed {
		t.Fatal("expected completed=false when no result event is present")
	}
}

func TestReadSessionErrorWithResultSetsCompleted(t *testing.T) {
	runtimeDir := t.TempDir()
	sessionID := "cook-a"
	sessionPath := filepath.Join(runtimeDir, "sessions", sessionID)
	if err := os.MkdirAll(sessionPath, 0o755); err != nil {
		t.Fatalf("mkdir session path: %v", err)
	}

	canonical := strings.Join([]string{
		`{"provider":"claude","type":"init","message":"started","timestamp":"2026-02-22T15:00:00Z"}`,
		`{"provider":"claude","type":"error","message":"boom","timestamp":"2026-02-22T15:00:01Z"}`,
		`{"provider":"claude","type":"result","message":"turn complete","timestamp":"2026-02-22T15:00:02Z","cost_usd":0.10,"tokens_in":100,"tokens_out":250}`,
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(sessionPath, "canonical.ndjson"), []byte(canonical), 0o644); err != nil {
		t.Fatalf("write canonical events: %v", err)
	}

	reader := NewCanonicalClaimsReader(runtimeDir)
	claims, err := reader.ReadSession(sessionID)
	if err != nil {
		t.Fatalf("read session claims: %v", err)
	}
	if claims.Failed {
		t.Fatal("error events are transient; failed should not be set")
	}
	if !claims.Completed {
		t.Fatal("expected completed=true when result event is present")
	}
}

func TestReadSessionClaudeCumulativeCostDeltas(t *testing.T) {
	runtimeDir := t.TempDir()
	sessionID := "schedule-multi"
	sessionPath := filepath.Join(runtimeDir, "sessions", sessionID)
	if err := os.MkdirAll(sessionPath, 0o755); err != nil {
		t.Fatalf("mkdir session path: %v", err)
	}

	canonical := strings.Join([]string{
		`{"provider":"claude","type":"init","message":"started","timestamp":"2026-12-30T15:00:00Z"}`,
		`{"provider":"claude","type":"result","message":"turn complete","timestamp":"2026-12-30T15:01:00Z","cost_usd":0.93,"tokens_in":14,"tokens_out":4245}`,
		`{"provider":"claude","type":"result","message":"turn complete","timestamp":"2026-12-30T15:02:00Z","cost_usd":1.35,"tokens_in":14,"tokens_out":5634}`,
		`{"provider":"claude","type":"result","message":"turn complete","timestamp":"2026-12-30T15:03:00Z","cost_usd":1.55,"tokens_in":8,"tokens_out":1653}`,
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(sessionPath, "canonical.ndjson"), []byte(canonical), 0o644); err != nil {
		t.Fatalf("write canonical events: %v", err)
	}

	reader := NewCanonicalClaimsReader(runtimeDir)
	claims, err := reader.ReadSession(sessionID)
	if err != nil {
		t.Fatalf("read session claims: %v", err)
	}
	if claims.TotalCostUSD < 1.5499 || claims.TotalCostUSD > 1.5501 {
		t.Fatalf("TotalCostUSD = %f, want 1.55", claims.TotalCostUSD)
	}
	if claims.TokensIn != 36 || claims.TokensOut != 11532 {
		t.Fatalf("tokens = (%d, %d), want (36, 11532)", claims.TokensIn, claims.TokensOut)
	}
}

func TestReadSessionTurnEndingErrorMarksFailedAndRecoversOnNextResult(t *testing.T) {
	runtimeDir := t.TempDir()
	sessionID := "cook-aborted"
	sessionPath := filepath.Join(runtimeDir, "sessions", sessionID)
	if err := os.MkdirAll(sessionPath, 0o755); err != nil {
		t.Fatalf("mkdir session path: %v", err)
	}

	// Non-scheduler cook whose turn terminates with is_error:true (turn_ended:true)
	// should be marked Failed (so monitor reaps it instead of leaving it a zombie).
	canonical := strings.Join([]string{
		`{"provider":"claude","type":"init","message":"started","timestamp":"2026-12-31T16:33:34Z"}`,
		`{"provider":"claude","type":"error","message":"turn failed","timestamp":"2026-12-31T16:39:45Z","cost_usd":4.02,"tokens_in":28,"tokens_out":33483,"turn_ended":true}`,
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(sessionPath, "canonical.ndjson"), []byte(canonical), 0o644); err != nil {
		t.Fatalf("write canonical events: %v", err)
	}

	reader := NewCanonicalClaimsReader(runtimeDir)
	claims, err := reader.ReadSession(sessionID)
	if err != nil {
		t.Fatalf("read session claims: %v", err)
	}
	if !claims.Failed {
		t.Fatal("expected failed=true when turn_ended error is present")
	}
	if claims.Completed {
		t.Fatal("expected completed=false when only a turn_ended error is present")
	}
	if claims.TotalCostUSD < 4.019 || claims.TotalCostUSD > 4.021 {
		t.Fatalf("TotalCostUSD = %f, want 4.02", claims.TotalCostUSD)
	}

	// If a later steerable turn succeeds (e.g. persistent scheduler recovering),
	// Failed resets to false and Completed becomes true.
	recovered := canonical + `{"provider":"claude","type":"result","message":"turn complete","timestamp":"2026-12-31T16:40:00Z","cost_usd":4.50,"tokens_in":10,"tokens_out":100}` + "\n"
	if err := os.WriteFile(filepath.Join(sessionPath, "canonical.ndjson"), []byte(recovered), 0o644); err != nil {
		t.Fatalf("rewrite canonical events: %v", err)
	}
	claims2, err := reader.ReadSession(sessionID)
	if err != nil {
		t.Fatalf("read recovered claims: %v", err)
	}
	if claims2.Failed || !claims2.Completed {
		t.Fatalf("expected Failed=false Completed=true after recovery, got Failed=%v Completed=%v", claims2.Failed, claims2.Completed)
	}
	if claims2.TotalCostUSD < 4.499 || claims2.TotalCostUSD > 4.501 {
		t.Fatalf("recovered TotalCostUSD = %f, want 4.50", claims2.TotalCostUSD)
	}
}
