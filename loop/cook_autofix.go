package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/poteto/noodle/internal/ingest"
	"github.com/poteto/noodle/internal/state"
)

// isHumanEscalationMessage reports whether a blocking stage message explicitly
// requests human intervention (e.g. Hard Invariant conflict or unapproved
// third-party crate), which should bypass auto-fix and park directly in /reviews.
func isHumanEscalationMessage(msg string) bool {
	trimmed := strings.TrimSpace(msg)
	upper := strings.ToUpper(trimmed)
	if strings.HasPrefix(upper, "ESCALATE:") || strings.Contains(upper, "\nESCALATE:") {
		return true
	}
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "hard invariant conflict") ||
		strings.Contains(lower, "unapproved third-party crate") ||
		strings.Contains(lower, "requires human approval") {
		return true
	}
	return false
}

// autoFixRoundsUsed counts how many auto-fix execute stages have already been
// inserted into an order.
func autoFixRoundsUsed(order state.OrderNode) int {
	rounds := 0
	for _, st := range order.Stages {
		if legacyExtraString(st.Extra, "reuse_worktree") != "" {
			rounds++
		}
	}
	return rounds
}

// tryQualityAutoFix checks whether a blocking quality rejection is eligible for
// an automatic in-place execute -> quality fix round on the same worktree.
// Returns (true, err) if auto-fix was scheduled (caller should NOT park in /reviews).
func (l *Loop) tryQualityAutoFix(ctx context.Context, cook *cookHandle, findings string) (bool, error) {
	maxRounds := l.config.Review.MaxAutoFixRounds
	if maxRounds <= 0 || cook == nil {
		return false, nil
	}
	if !isQualityStage(cook.stage.TaskKey, cook.stage.Skill) {
		return false, nil
	}
	wtName := strings.TrimSpace(cook.worktreeName)
	if wtName == "" {
		return false, nil
	}
	if isHumanEscalationMessage(findings) {
		l.logger.Info("blocking quality message requests human escalation; skipping auto-fix",
			"order", cook.orderID)
		return false, nil
	}
	if err := l.ensureCanonicalOrderFromOrders(cook.orderID); err != nil {
		return false, err
	}
	order, ok := l.canonical.Orders[cook.orderID]
	if !ok || order.Status.IsTerminal() {
		return false, nil
	}
	used := autoFixRoundsUsed(order)
	if used >= maxRounds {
		l.logger.Info("quality auto-fix budget exhausted; parking for human review",
			"order", cook.orderID, "rounds_used", used, "max_rounds", maxRounds)
		return false, nil
	}

	nextRound := used + 1
	if err := l.scheduleQualityAutoFix(ctx, cook, order, wtName, findings, nextRound, maxRounds); err != nil {
		return false, err
	}
	return true, nil
}

func (l *Loop) scheduleQualityAutoFix(
	ctx context.Context,
	cook *cookHandle,
	order state.OrderNode,
	wtName string,
	findings string,
	round int,
	maxRounds int,
) error {
	// Inherit provider/model/reasoning from the most recent execute stage.
	execProvider := strings.TrimSpace(l.config.Routing.Defaults.Provider)
	execModel := strings.TrimSpace(l.config.Routing.Defaults.Model)
	execReasoning := ""
	execRuntime := "process"
	execSkill := "execute"
	execOrigPrompt := ""
	for i := len(order.Stages) - 1; i >= 0; i-- {
		st := order.Stages[i]
		if strings.EqualFold(strings.TrimSpace(st.TaskKey), "execute") || strings.EqualFold(strings.TrimSpace(st.Skill), "execute") {
			execProvider = nonEmpty(st.Provider, execProvider)
			execModel = nonEmpty(st.Model, execModel)
			execReasoning = strings.TrimSpace(st.ReasoningLevel)
			execRuntime = nonEmpty(st.Runtime, execRuntime)
			execSkill = nonEmpty(st.Skill, "execute")
			execOrigPrompt = strings.TrimSpace(st.Prompt)
			break
		}
	}

	rawWt, _ := json.Marshal(wtName)
	rawRound, _ := json.Marshal(strconv.Itoa(round))
	fixExtra := map[string]json.RawMessage{
		"reuse_worktree": rawWt,
		"autofix_round":  rawRound,
	}

	fixPrompt := buildAutoFixPrompt(cook.orderID, wtName, round, maxRounds, findings, execOrigPrompt)
	fixStage := Stage{
		TaskKey:        "execute",
		Skill:          execSkill,
		Provider:       execProvider,
		Model:          execModel,
		ReasoningLevel: execReasoning,
		Runtime:        execRuntime,
		Prompt:         fixPrompt,
		Extra:          fixExtra,
		Status:         StageStatusPending,
	}
	reQualityStage := Stage{
		TaskKey:        nonEmpty(cook.stage.TaskKey, "quality"),
		Skill:          nonEmpty(cook.stage.Skill, "quality"),
		Provider:       strings.TrimSpace(cook.stage.Provider),
		Model:          strings.TrimSpace(cook.stage.Model),
		ReasoningLevel: strings.TrimSpace(cook.stage.ReasoningLevel),
		Runtime:        nonEmpty(cook.stage.Runtime, "process"),
		Prompt:         strings.TrimSpace(cook.stage.Prompt),
		ExtraPrompt:    strings.TrimSpace(cook.stage.ExtraPrompt),
		Status:         StageStatusPending,
	}

	// Insert the two new pending stages into canonical state right after the rejected quality stage.
	insertAt := cook.stageIndex + 1
	if insertAt > len(order.Stages) {
		insertAt = len(order.Stages)
	}
	newCanonical := make([]state.StageNode, 0, len(order.Stages)+2)
	newCanonical = append(newCanonical, order.Stages[:insertAt]...)
	newCanonical = append(newCanonical,
		stageToCanonicalNode(insertAt, fixStage),
		stageToCanonicalNode(insertAt+1, reQualityStage),
	)
	for _, tail := range order.Stages[insertAt:] {
		tail.StageIndex = len(newCanonical)
		newCanonical = append(newCanonical, tail)
	}
	order.Stages = newCanonical
	order.Status = state.OrderActive
	order.UpdatedAt = l.deps.Now().UTC()
	l.canonical.Orders[cook.orderID] = order
	if err := l.persistCanonicalCheckpoint(); err != nil {
		return err
	}

	// Mirror inserted stages into legacy orders.json before completing the current stage.
	if err := l.mutateProjectedMirrorState(func(orders *OrdersFile) (bool, error) {
		for i := range orders.Orders {
			if orders.Orders[i].ID != cook.orderID {
				continue
			}
			stages := orders.Orders[i].Stages
			pos := insertAt
			if pos > len(stages) {
				pos = len(stages)
			}
			updated := make([]Stage, 0, len(stages)+2)
			updated = append(updated, stages[:pos]...)
			updated = append(updated, fixStage, reQualityStage)
			updated = append(updated, stages[pos:]...)
			orders.Orders[i].Stages = updated
			orders.Orders[i].Status = OrderStatusActive
			return true, nil
		}
		return false, nil
	}); err != nil {
		return err
	}

	// Mark the rejecting quality stage completed (non-mergeable) so Noodle
	// dispatches the auto-fix execute stage on the very next cycle.
	if err := l.emitEventChecked(ingest.EventStageCompleted, l.mergeLifecyclePayload(cook, false)); err != nil {
		return err
	}
	note := fmt.Sprintf("Quality auto-fix round %d/%d scheduled on worktree %s", round, maxRounds, wtName)
	if err := l.advanceAndPersist(ctx, cook, &note); err != nil {
		return err
	}
	l.logger.Info("scheduled automatic quality fix round on same worktree",
		"order", cook.orderID, "round", round, "max_rounds", maxRounds, "worktree", wtName)
	l.forwardToScheduler(cook, "quality_autofix",
		fmt.Sprintf("Auto-fix round %d/%d queued on existing worktree %s for findings: %s", round, maxRounds, wtName, findings), nil)
	return nil
}

func stageToCanonicalNode(idx int, st Stage) state.StageNode {
	return state.StageNode{
		StageIndex:     idx,
		TaskKey:        strings.TrimSpace(st.TaskKey),
		Prompt:         strings.TrimSpace(st.Prompt),
		Skill:          strings.TrimSpace(st.Skill),
		Provider:       strings.TrimSpace(st.Provider),
		Model:          strings.TrimSpace(st.Model),
		ReasoningLevel: strings.TrimSpace(st.ReasoningLevel),
		Runtime:        nonEmpty(st.Runtime, "process"),
		Group:          st.Group,
		Status:         state.StagePending,
		Extra:          cloneLegacyExtra(st.Extra),
		ExtraPrompt:    strings.TrimSpace(st.ExtraPrompt),
	}
}

func buildAutoFixPrompt(orderID, wtName string, round, maxRounds int, findings, origPrompt string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Quality auto-fix round %d/%d for %s on existing unmerged worktree %q.\n\n", round, maxRounds, orderID, wtName)
	b.WriteString("Fix EVERY blocking finding reported by the independent quality review below directly on this branch. ")
	b.WriteString("Do NOT discard prior valid commits — build cleanly on top of them, add regression tests that fail without your fixes, re-run all required verification gates (cargo xtask verify, formal/mutants/check-chat as applicable), append a row to docs/decisions/, commit with proper Linear magic-word footers, and yield.\n\n")
	fmt.Fprintf(&b, "Blocking quality findings:\n%s\n", strings.TrimSpace(findings))
	if origPrompt != "" {
		fmt.Fprintf(&b, "\nOriginal task brief (for scope reference):\n%s\n", origPrompt)
	}
	return b.String()
}

// autofixHandoffContext builds prompt context when an execute fix stage reuses
// an existing unmerged worktree from a prior pass.
func autofixHandoffContext(worktreePath, name, baseRef string) string {
	if strings.TrimSpace(baseRef) == "" {
		baseRef = "main"
	}
	out, err := exec.Command("git", "-C", worktreePath, "log", baseRef+"..HEAD", "--oneline").Output()
	if err != nil {
		return fmt.Sprintf("You are continuing directly on existing worktree %q to fix blocking quality review findings. Keep existing valid commits and add fix commits on top.", name)
	}
	lines := strings.TrimSpace(string(out))
	if lines == "" {
		return fmt.Sprintf("You are continuing directly on existing worktree %q to fix blocking quality review findings.", name)
	}
	commits := strings.Split(lines, "\n")
	return fmt.Sprintf(
		"You are continuing directly on existing unmerged worktree %q (%d commit(s) ahead of %s):\n%s\n\nFix the blocking quality findings in place on this branch without discarding prior valid work.",
		name, len(commits), baseRef, lines,
	)
}
