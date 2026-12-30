package parse

import "testing"

func TestDetectProviderRoutesAgyEvents(t *testing.T) {
	lines := []string{
		`{"event":"init","conversation_id":"c1","init":{"cwd":"/tmp","permission_mode":"always-proceed"}}`,
		`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"agent_response","text_delta":"hi"}}`,
		`{"event":"result","result":{"status":"SUCCESS","response":"hi\n"}}`,
	}
	for _, line := range lines {
		provider, err := DetectProvider([]byte(line))
		if err != nil {
			t.Fatalf("DetectProvider(%s) error: %v", line, err)
		}
		if provider != "agy" {
			t.Fatalf("DetectProvider(%s) = %q, want agy", line, provider)
		}
	}
}

func TestAgyAdapterParsesStreamLifecycle(t *testing.T) {
	reg := NewRegistry()

	// init
	provider, events, err := reg.ParseLine([]byte(`{"event":"init","_ts":"2026-12-29T12:00:00Z","init":{"cwd":"/tmp"}}`))
	if err != nil || provider != "agy" || len(events) != 1 || events[0].Type != EventInit {
		t.Fatalf("init parse = (%q, %#v, %v)", provider, events, err)
	}

	// streaming text delta
	_, events, err = reg.ParseLine([]byte(`{"event":"step_update","step_update":{"state":"ACTIVE","step_type":"agent_response","text_delta":"hello "}}`))
	if err != nil || len(events) != 1 || events[0].Type != EventDelta || events[0].Message != "hello " {
		t.Fatalf("delta parse = (%#v, %v)", events, err)
	}

	// tool completion (command)
	_, events, err = reg.ParseLine([]byte(`{"event":"step_update","step_update":{"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"cargo test"}}}}`))
	if err != nil || len(events) != 1 || events[0].Type != EventAction || events[0].Message != "$ cargo test" {
		t.Fatalf("tool command parse = (%#v, %v)", events, err)
	}

	// tool error
	_, events, err = reg.ParseLine([]byte(`{"event":"step_update","step_update":{"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","error":{"type":"not_found","message":"file missing"}}}}`))
	if err != nil || len(events) != 1 || events[0].Type != EventError || events[0].Message != "read_file: file missing" {
		t.Fatalf("tool error parse = (%#v, %v)", events, err)
	}

	// result success
	_, events, err = reg.ParseLine([]byte(`{"event":"result","result":{"status":"SUCCESS","response":"all done\n","usage":{"input_tokens":120,"output_tokens":45}}}`))
	if err != nil || len(events) != 2 {
		t.Fatalf("result success parse = (%#v, %v)", events, err)
	}
	if events[0].Type != EventAction || events[0].Message != "text:all done" {
		t.Fatalf("result action = %#v", events[0])
	}
	if events[1].Type != EventResult || events[1].TokensIn != 120 || events[1].TokensOut != 45 {
		t.Fatalf("result event = %#v", events[1])
	}

	// result failure
	_, events, err = reg.ParseLine([]byte(`{"event":"result","result":{"status":"FAILED","error":"quota exceeded","usage":{"input_tokens":10,"output_tokens":0}}}`))
	if err != nil || len(events) != 1 || events[0].Type != EventError || events[0].Message != "quota exceeded" {
		t.Fatalf("result failure parse = (%#v, %v)", events, err)
	}
}
