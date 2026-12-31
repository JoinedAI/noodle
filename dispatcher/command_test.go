package dispatcher

import (
	"strings"
	"testing"
)

func TestBuildDispatchEnvStripsProviderAPIKeys(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-test")
	t.Setenv("OPENAI_API_KEY", "sk-openai-test")
	t.Setenv("GEMINI_API_KEY", "gem-test")
	t.Setenv("GOOGLE_API_KEY", "goog-test")
	t.Setenv("NOODLE_KEEP_TEST", "keep-me")

	env := buildDispatchEnv(DispatchRequest{
		WorktreePath:   "/tmp/wt",
		Provider:       "claude",
		Model:          "claude-opus-5-6",
		ReasoningLevel: "high",
	})

	present := make(map[string]string, len(env))
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			present[k] = v
		}
	}

	for _, forbidden := range []string{
		"CLAUDECODE",
		"ANTHROPIC_API_KEY",
		"OPENAI_API_KEY",
		"GEMINI_API_KEY",
		"GOOGLE_API_KEY",
	} {
		if _, exists := present[forbidden]; exists {
			t.Fatalf("expected %s to be stripped from spawned CLI env", forbidden)
		}
	}
	if present["NOODLE_KEEP_TEST"] != "keep-me" {
		t.Fatalf("expected non-API env var preserved, got %q", present["NOODLE_KEEP_TEST"])
	}
	if present["NOODLE_PROVIDER"] != "claude" || present["NOODLE_REASONING_LEVEL"] != "high" {
		t.Fatalf("expected Noodle dispatch env vars set, got provider=%q reasoning=%q", present["NOODLE_PROVIDER"], present["NOODLE_REASONING_LEVEL"])
	}
}
