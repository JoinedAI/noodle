package parse

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/poteto/noodle/internal/stringx"
)

type AgyAdapter struct{}

type agyLine struct {
	Event      string          `json:"event"`
	Timestamp  json.RawMessage `json:"timestamp"`
	Injected   json.RawMessage `json:"_ts"`
	StepUpdate *agyStepUpdate  `json:"step_update"`
	Result     *agyResult      `json:"result"`
}

type agyStepUpdate struct {
	State     string       `json:"state"`
	StepType  string       `json:"step_type"`
	ToolName  string       `json:"tool_name"`
	TextDelta string       `json:"text_delta"`
	ToolInfo  *agyToolInfo `json:"tool_info"`
}

type agyToolInfo struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
	Error      *agyToolError   `json:"error"`
}

type agyToolError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type agyResult struct {
	Status   string    `json:"status"`
	Response string    `json:"response"`
	Error    string    `json:"error"`
	Usage    *agyUsage `json:"usage"`
}

type agyUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

func (AgyAdapter) Parse(line []byte) ([]CanonicalEvent, error) {
	var payload agyLine
	if err := json.Unmarshal(line, &payload); err != nil {
		return nil, err
	}

	ts := parseTimestamp(parseTimestampField(payload.Injected), parseTimestampField(payload.Timestamp))
	switch strings.ToLower(strings.TrimSpace(payload.Event)) {
	case "init":
		return []CanonicalEvent{{
			Type:      EventInit,
			Message:   "agy session started",
			Timestamp: ts,
		}}, nil

	case "step_update":
		if payload.StepUpdate == nil {
			return nil, nil
		}
		return parseAgyStepUpdate(payload.StepUpdate, ts), nil

	case "result":
		if payload.Result == nil {
			return []CanonicalEvent{{
				Type:      EventResult,
				Message:   "turn complete",
				Timestamp: ts,
			}}, nil
		}
		return parseAgyResult(payload.Result, ts), nil

	default:
		return nil, nil
	}
}

func parseAgyStepUpdate(step *agyStepUpdate, ts time.Time) []CanonicalEvent {
	stepType := strings.ToLower(strings.TrimSpace(step.StepType))
	state := strings.ToUpper(strings.TrimSpace(step.State))

	switch stepType {
	case "agent_response":
		if step.TextDelta == "" {
			return nil
		}
		return []CanonicalEvent{{
			Type:      EventDelta,
			Message:   step.TextDelta,
			Timestamp: ts,
		}}

	case "tool":
		if state != "DONE" {
			return nil
		}
		toolName := strings.TrimSpace(step.ToolName)
		var params json.RawMessage
		if step.ToolInfo != nil {
			if name := strings.TrimSpace(step.ToolInfo.Name); name != "" {
				toolName = name
			}
			params = step.ToolInfo.Parameters
			if step.ToolInfo.Error != nil {
				errMsg := stringx.FirstNonEmpty(step.ToolInfo.Error.Message, step.ToolInfo.Error.Type, "tool failed")
				if toolName != "" {
					errMsg = toolName + ": " + errMsg
				}
				return []CanonicalEvent{{
					Type:      EventError,
					Message:   errMsg,
					Timestamp: ts,
				}}
			}
		}
		return []CanonicalEvent{{
			Type:      EventAction,
			Message:   summarizeAgyTool(toolName, params),
			Timestamp: ts,
		}}

	default:
		return nil
	}
}

func parseAgyResult(res *agyResult, ts time.Time) []CanonicalEvent {
	var tokensIn, tokensOut int
	if res.Usage != nil {
		tokensIn = res.Usage.InputTokens
		tokensOut = res.Usage.OutputTokens
	}

	status := strings.ToUpper(strings.TrimSpace(res.Status))
	if strings.TrimSpace(res.Error) != "" || (status != "" && status != "SUCCESS") {
		return []CanonicalEvent{{
			Type:      EventError,
			Message:   stringx.FirstNonEmpty(res.Error, res.Status, "turn failed"),
			Timestamp: ts,
			TokensIn:  tokensIn,
			TokensOut: tokensOut,
		}}
	}

	events := make([]CanonicalEvent, 0, 2)
	if text := strings.TrimSpace(res.Response); text != "" {
		events = append(events, CanonicalEvent{
			Type:      EventAction,
			Message:   "text:" + text,
			Timestamp: ts,
		})
	}
	events = append(events, CanonicalEvent{
		Type:      EventResult,
		Message:   "turn complete",
		Timestamp: ts,
		TokensIn:  tokensIn,
		TokensOut: tokensOut,
	})
	return events
}

func summarizeAgyTool(name string, params json.RawMessage) string {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "tool"
	}
	for _, key := range []string{"CommandLine", "command"} {
		if cmd := extractStringField(params, key); cmd != "" {
			return "$ " + cmd
		}
	}
	for _, key := range []string{"Path", "TargetFile", "AbsolutePath", "file_path"} {
		if path := extractStringField(params, key); path != "" {
			return name + " " + path
		}
	}
	for _, key := range []string{"Query", "pattern"} {
		if query := extractStringField(params, key); query != "" {
			return name + " " + query
		}
	}
	return name
}
