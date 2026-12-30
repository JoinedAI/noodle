package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/poteto/noodle/cmdmeta"
	"github.com/poteto/noodle/internal/inspect"
	"github.com/spf13/cobra"
)

type inspectFlags struct {
	jsonOutput bool
	errorsOnly bool
	watch      bool
	waitChange bool
	tail       int
	interval   time.Duration
	timeout    time.Duration
	serverURL  string
}

func newInspectCmd(app *App) *cobra.Command {
	var flags inspectFlags

	cmd := &cobra.Command{
		Use:   "inspect [session-id]",
		Short: cmdmeta.Short("inspect"),
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sessionQuery := ""
			if len(args) == 1 {
				sessionQuery = args[0]
			}
			return runInspect(cmd.Context(), app, sessionQuery, flags)
		},
	}

	cmd.Flags().BoolVar(&flags.jsonOutput, "json", false, "Output structured JSON")
	cmd.Flags().BoolVar(&flags.errorsOnly, "errors", false, "Show only errors and anomalies")
	cmd.Flags().IntVar(&flags.tail, "tail", 30, "Number of recent events to show for a session")
	cmd.Flags().BoolVarP(&flags.watch, "watch", "w", false, "Continuously print updates when run state changes")
	cmd.Flags().BoolVar(&flags.waitChange, "wait", false, "Block until the next run state change, print the report, and exit")
	cmd.Flags().DurationVar(&flags.interval, "interval", 3*time.Second, "Poll interval for --watch and --wait")
	cmd.Flags().DurationVar(&flags.timeout, "timeout", 0, "Optional timeout for --watch and --wait (0 = no timeout)")
	cmd.Flags().StringVar(&flags.serverURL, "url", "", "Override Noodle server base URL (default: http://127.0.0.1:<server.port>)")

	return cmd
}

func runInspect(ctx context.Context, app *App, sessionQuery string, flags inspectFlags) error {
	runtimeDir, err := app.RuntimeDir()
	if err != nil {
		return err
	}

	if sessionQuery != "" {
		report, err := inspect.LoadSession(runtimeDir, sessionQuery, flags.tail, flags.errorsOnly)
		if err != nil {
			return err
		}
		return writeInspectOutput(report, flags.jsonOutput, func() string {
			return inspect.FormatSession(report, flags.errorsOnly)
		})
	}

	serverURL := flags.serverURL
	if serverURL == "" {
		port := app.Config.Server.Port
		if port <= 0 {
			port = 3000
		}
		serverURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	opts := inspect.Options{
		RuntimeDir: runtimeDir,
		ServerURL:  serverURL,
	}

	if !flags.watch && !flags.waitChange {
		report, err := inspect.LoadReport(ctx, opts)
		if err != nil {
			return err
		}
		return writeInspectOutput(report, flags.jsonOutput, func() string {
			return inspect.FormatReport(report, flags.errorsOnly)
		})
	}

	return watchInspect(ctx, opts, flags)
}

func watchInspect(ctx context.Context, opts inspect.Options, flags inspectFlags) error {
	interval := flags.interval
	if interval <= 0 {
		interval = 3 * time.Second
	}
	if flags.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, flags.timeout)
		defer cancel()
	}

	initial, err := inspect.LoadReport(ctx, opts)
	if err != nil {
		return err
	}
	lastFingerprint := inspect.Fingerprint(initial)

	if flags.watch {
		if err := writeInspectOutput(initial, flags.jsonOutput, func() string {
			return inspect.FormatReport(initial, flags.errorsOnly)
		}); err != nil {
			return err
		}
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			if ctx.Err() == context.DeadlineExceeded {
				return fmt.Errorf("inspect timed out without state change")
			}
			return nil
		case <-ticker.C:
			current, err := inspect.LoadReport(ctx, opts)
			if err != nil {
				continue
			}
			fp := inspect.Fingerprint(current)
			if fp == lastFingerprint {
				continue
			}
			lastFingerprint = fp
			if flags.watch && !flags.jsonOutput {
				fmt.Fprintln(os.Stdout, "---")
			}
			if err := writeInspectOutput(current, flags.jsonOutput, func() string {
				return inspect.FormatReport(current, flags.errorsOnly)
			}); err != nil {
				return err
			}
			if flags.waitChange {
				return nil
			}
		}
	}
}

func writeInspectOutput(v any, asJSON bool, formatText func() string) error {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	_, err := fmt.Fprint(os.Stdout, formatText())
	return err
}
