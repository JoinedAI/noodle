package dispatcher

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestAgyBaseArgsAndEffort(t *testing.T) {
	req := DispatchRequest{
		Provider:       "agy",
		Model:          "gemini-4-neon-xhigh",
		ReasoningLevel: "xhigh",
	}
	args := agyBaseArgs(req)
	want := []string{
		"--dangerously-skip-permissions",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--model", "gemini-4-neon-xhigh",
		"--effort", "xhigh",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("agyBaseArgs = %v, want %v", args, want)
	}
}

func TestCodexBaseArgsWithReasoningLevel(t *testing.T) {
	req := DispatchRequest{
		Provider:       "codex",
		Model:          "gpt-6.3-astra",
		ReasoningLevel: "high",
	}
	args := codexBaseArgs(req)
	if !slices.Contains(args, "--effort") || !slices.Contains(args, "high") {
		t.Fatalf("codexBaseArgs missing --effort high: %v", args)
	}
}

func TestComposePromptsFoldsSkillForAgy(t *testing.T) {
	sys, final := composePrompts("agy", "do the task", "preamble text", "skill instructions")
	if sys != "" {
		t.Fatalf("agy system prompt = %q, want empty", sys)
	}
	if !strings.Contains(final, "preamble text") ||
		!strings.Contains(final, "skill instructions") ||
		!strings.Contains(final, "do the task") {
		t.Fatalf("agy composed prompt missing sections: %q", final)
	}
}

func TestEncodeAgyUserMessage(t *testing.T) {
	data, err := encodeAgyUserMessage("hello world")
	if err != nil {
		t.Fatalf("encodeAgyUserMessage: %v", err)
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		t.Fatalf("expected trailing newline in %q", string(data))
	}
	var parsed struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal agy user message: %v", err)
	}
	if parsed.Event != "user" || parsed.Message.Content != "hello world" {
		t.Fatalf("parsed = %#v", parsed)
	}
}
