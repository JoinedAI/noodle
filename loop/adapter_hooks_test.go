package loop

import (
	"context"
	"testing"

	"github.com/poteto/noodle/adapter"
	"github.com/poteto/noodle/config"
)

type recordingAdapterRunner struct {
	calls []recordedAdapterCall
}

type recordedAdapterCall struct {
	adapterName string
	action      string
	args        []string
}

func (r *recordingAdapterRunner) Run(_ context.Context, adapterName, action string, options adapter.RunOptions) (string, error) {
	r.calls = append(r.calls, recordedAdapterCall{
		adapterName: adapterName,
		action:      action,
		args:        append([]string(nil), options.Args...),
	})
	return "", nil
}

func TestRunOptionalBacklogHookOnlyRunsWhenConfigured(t *testing.T) {
	rec := &recordingAdapterRunner{}
	l := &Loop{
		config: config.Config{
			Adapters: map[string]config.AdapterConfig{
				"backlog": {
					Scripts: map[string]string{
						"sync":  "adapters/backlog-sync",
						"done":  "adapters/backlog-done",
						"start": "adapters/backlog-start",
					},
				},
			},
		},
		deps: Dependencies{
			Adapter: rec,
		},
	}

	l.runOptionalBacklogHook(context.Background(), "start", "JND-12")
	l.runOptionalBacklogHook(context.Background(), "review", "JND-12", "awaiting approval")
	l.runOptionalBacklogHook(context.Background(), "fail", "JND-12", "tests failed")

	if len(rec.calls) != 1 {
		t.Fatalf("recorded calls = %#v, want 1 call (start only)", rec.calls)
	}
	call := rec.calls[0]
	if call.adapterName != "backlog" || call.action != "start" || len(call.args) != 1 || call.args[0] != "JND-12" {
		t.Fatalf("unexpected call: %#v", call)
	}
}
