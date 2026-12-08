package cli

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// agentsCmd lists the active agent and the agent backends available through
// the configured gateway. "/model" is kept as an alias for backwards
// compatibility, so switching with "/model <id>" still works.
func (r *REPL) agentsCmd(ctx context.Context, arg string) {
	if r.agent == nil {
		fmt.Fprintf(r.out, "%sno agent is configured%s\n", red, reset)
		return
	}
	sel, ok := r.agent.Models()
	if ok && arg != "" {
		sel.SetModel(arg)
		r.model = arg
		fmt.Fprintf(r.out, "%smodel → %s%s\n", yellow, arg, reset)
		return
	}

	fmt.Fprintf(r.out, "\n%sAgents%s\n", bold, reset)
	fmt.Fprintf(r.out, "  %s● %s%s %s(active)%s\n", green, r.agentLabel(), reset, dim, reset)
	fmt.Fprintf(r.out, "    model    %s\n", r.model)
	fmt.Fprintf(r.out, "    steps    %s\n", r.agent.StepLabel())
	fmt.Fprintf(r.out, "    tools    %s\n", r.agentToolNames())
	fmt.Fprintf(r.out, "    approval %s\n", r.approvalLabel())

	if !ok {
		fmt.Fprintf(r.out, "\n  %sagent backends cannot be listed by this client%s\n", dim, reset)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ids, err := sel.ListModels(ctx)
	fmt.Fprintf(r.out, "\n%sAvailable agent backends%s %s(switch with /agents <id> or /model <id>)%s\n", bold, reset, dim, reset)
	if err != nil {
		fmt.Fprintf(r.out, "  %s✗ %v%s\n", red, err, reset)
		return
	}
	if len(ids) == 0 {
		fmt.Fprintf(r.out, "  %snone reported%s\n", dim, reset)
		return
	}
	for _, id := range ids {
		mark := "  "
		if id == sel.Model() {
			mark = green + "● " + reset
		}
		fmt.Fprintf(r.out, "%s%s\n", mark, id)
	}
}

// agentLabel names the one agent this process runs.
func (r *REPL) agentLabel() string { return "kodingin" }

func (r *REPL) approvalLabel() string {
	if r.autoApprove {
		return "auto-approve"
	}
	return "ask before writes and shell"
}

func (r *REPL) agentToolNames() string {
	tools := r.agent.Tools()
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name())
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// unlimitedStepsCmd handles /unlisteps-on and /unlisteps-off.
func (r *REPL) unlimitedStepsCmd(on bool) {
	if r.agent == nil {
		fmt.Fprintf(r.out, "%sno agent is configured%s\n", red, reset)
		return
	}
	r.agent.SetUnlimitedSteps(on)
	if on {
		fmt.Fprintf(r.out, "%sunlimited steps: on (no %d-step cap; Esc cancels a turn)%s\n", yellow, r.agent.MaxSteps(), reset)
		return
	}
	fmt.Fprintf(r.out, "%sunlimited steps: off (cap %d steps)%s\n", yellow, r.agent.MaxSteps(), reset)
}

// stepLabel reports the effective step limit without an agent (used by /status
// in minimal REPL setups).
func (r *REPL) stepLabel() string {
	if r.agent == nil {
		return "unavailable"
	}
	return r.agent.StepLabel()
}
