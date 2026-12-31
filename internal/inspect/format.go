package inspect

import (
	"fmt"
	"sort"
	"strings"
)

// FormatReport renders a concise, scannable overview of a Noodle run.
func FormatReport(r Report, errorsOnly bool) string {
	var b strings.Builder

	if !errorsOnly {
		source := r.Source
		if r.ServerURL != "" {
			source += " " + r.ServerURL
		}
		modeLabel := firstNonEmpty(r.Mode, "unknown")
		if r.Landing != "" {
			modeLabel += "/" + r.Landing
		}
		fmt.Fprintf(&b, "LOOP: %s | mode=%s | source=%s | cost=$%.2f | active=%d | orders=%d | reviews=%d | problems=%d\n",
			firstNonEmpty(r.LoopState, "unknown"),
			modeLabel,
			source,
			r.TotalCostUSD,
			len(r.ActiveSessions),
			len(r.Orders),
			len(r.PendingReviews),
			len(r.Problems),
		)

		if len(r.ActiveSessions) > 0 {
			b.WriteString("\nACTIVE SESSIONS:\n")
			for _, s := range r.ActiveSessions {
				label := s.ID
				if s.DisplayName != "" {
					label = fmt.Sprintf("%s (%s)", s.DisplayName, s.ID)
				}
				fmt.Fprintf(&b, "  * %s [%s] %s/%s cost=$%.2f errs=%d stderr=%dB\n",
					label, s.Status, s.Provider, s.Model, s.TotalCostUSD, s.ErrorCount, s.StderrBytes)
				if s.CurrentAction != "" {
					fmt.Fprintf(&b, "    action: %s\n", singleLine(s.CurrentAction, 140))
				}
			}
		}

		if len(r.Orders) > 0 {
			b.WriteString("\nORDERS:\n")
			for _, o := range r.Orders {
				title := o.Title
				if title != "" {
					title = " — " + singleLine(title, 80)
				}
				fmt.Fprintf(&b, "  * %s [%s]%s\n", o.ID, o.Status, title)
				for _, st := range o.Stages {
					sess := ""
					if st.SessionID != "" {
						sess = " session=" + st.SessionID
					}
					fmt.Fprintf(&b, "    [%d] %s (%s) %s/%s%s\n",
						st.Index, firstNonEmpty(st.TaskKey, st.Skill, "stage"), st.Status, st.Provider, st.Model, sess)
				}
			}
		}

		if len(r.PendingReviews) > 0 {
			b.WriteString("\nPENDING REVIEWS:\n")
			for _, pr := range r.PendingReviews {
				if pr.ReviewKind == "pr" || pr.PRURL != "" {
					fmt.Fprintf(&b, "  * %s [PR #%d] %s (%s) — %s\n",
						pr.OrderID, pr.PRNumber, pr.PRURL, pr.PRBranch, pr.Reason)
				} else {
					fmt.Fprintf(&b, "  * %s stage %d (%s) session=%s worktree=%s — %s\n",
						pr.OrderID, pr.StageIndex, pr.TaskKey, pr.SessionID, pr.WorktreeName, pr.Reason)
				}
			}
		}

		if len(r.ActionNeeded) > 0 {
			b.WriteString("\nACTION NEEDED:\n")
			for _, item := range r.ActionNeeded {
				fmt.Fprintf(&b, "  * %s\n", item)
			}
		}
	}

	if len(r.Problems) > 0 {
		if !errorsOnly {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "PROBLEMS (%d):\n", len(r.Problems))
		for _, p := range r.Problems {
			scope := ""
			if p.SessionID != "" {
				scope += " session=" + p.SessionID
			}
			if p.OrderID != "" {
				scope += " order=" + p.OrderID
			}
			ts := ""
			if !p.At.IsZero() {
				ts = " " + p.At.Format("15:04:05")
			}
			fmt.Fprintf(&b, "  ! [%s/%s]%s%s: %s\n", p.Severity, p.Kind, scope, ts, singleLine(p.Message, 200))
		}
	} else if errorsOnly {
		b.WriteString("PROBLEMS (0): none\n")
	}

	return b.String()
}

// FormatSession renders detailed diagnostics and event trace for one session.
func FormatSession(s SessionReport, errorsOnly bool) string {
	var b strings.Builder

	label := s.SessionID
	if s.DisplayName != "" {
		label = fmt.Sprintf("%s (%s)", s.DisplayName, s.SessionID)
	}
	fmt.Fprintf(&b, "SESSION: %s\n", label)
	fmt.Fprintf(&b, "  status=%s provider=%s model=%s skill=%s cost=$%.2f duration=%ds events=%d errors=%d stderr=%dB\n",
		s.Status, s.Provider, s.Model, s.Skill, s.TotalCostUSD, s.DurationSeconds, s.TotalEvents, len(s.Errors), s.StderrBytes)
	if s.WorktreePath != "" {
		fmt.Fprintf(&b, "  worktree=%s\n", s.WorktreePath)
	}
	if s.Title != "" {
		fmt.Fprintf(&b, "  title=%s\n", singleLine(s.Title, 120))
	}

	if len(s.RawLineTypes) > 0 && !errorsOnly {
		keys := make([]string, 0, len(s.RawLineTypes))
		for k := range s.RawLineTypes {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%d", k, s.RawLineTypes[k]))
		}
		fmt.Fprintf(&b, "  raw_types: %s\n", strings.Join(parts, ", "))
	}

	if s.StderrTail != "" {
		b.WriteString("\nSTDERR:\n")
		for _, line := range strings.Split(s.StderrTail, "\n") {
			fmt.Fprintf(&b, "  %s\n", line)
		}
	}

	if len(s.Errors) > 0 {
		fmt.Fprintf(&b, "\nERRORS (%d):\n", len(s.Errors))
		for _, ev := range s.Errors {
			ts := ""
			if !ev.Timestamp.IsZero() {
				ts = ev.Timestamp.Format("15:04:05") + " "
			}
			fmt.Fprintf(&b, "  ! %s%s\n", ts, singleLine(ev.Message, 240))
		}
	} else if errorsOnly {
		b.WriteString("\nERRORS (0): none\n")
	}

	if !errorsOnly && len(s.RecentEvents) > 0 {
		fmt.Fprintf(&b, "\nRECENT EVENTS (showing %d of %d):\n", len(s.RecentEvents), s.TotalEvents)
		for _, ev := range s.RecentEvents {
			ts := ""
			if !ev.Timestamp.IsZero() {
				ts = ev.Timestamp.Format("15:04:05") + " "
			}
			fmt.Fprintf(&b, "  %s[%s] %s\n", ts, ev.Type, singleLine(ev.Message, 180))
		}
	}

	return b.String()
}

func singleLine(s string, maxLen int) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	if maxLen > 0 && len(s) > maxLen {
		return s[:maxLen-3] + "..."
	}
	return s
}
