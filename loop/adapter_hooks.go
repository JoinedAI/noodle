package loop

import (
	"context"
	"strings"

	"github.com/poteto/noodle/adapter"
)

func (l *Loop) hasAdapterScript(adapterName, action string) bool {
	if l == nil || l.config.Adapters == nil {
		return false
	}
	cfg, ok := l.config.Adapters[adapterName]
	if !ok || cfg.Scripts == nil {
		return false
	}
	return strings.TrimSpace(cfg.Scripts[action]) != ""
}

// runOptionalBacklogHook fires an optional backlog adapter lifecycle action
// (such as start, review, or fail) when explicitly configured in .noodle.toml.
// Unconfigured actions are a no-op; transient errors log warnings without
// disrupting the control loop.
func (l *Loop) runOptionalBacklogHook(ctx context.Context, action string, args ...string) {
	if !l.hasAdapterScript("backlog", action) || l.deps.Adapter == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := l.deps.Adapter.Run(ctx, "backlog", action, adapter.RunOptions{Args: args}); err != nil {
		if isMissingAdapter(err) {
			return
		}
		if l.logger != nil {
			l.logger.Warn("backlog lifecycle hook failed",
				"action", action,
				"args", args,
				"error", err,
			)
		}
	}
}
