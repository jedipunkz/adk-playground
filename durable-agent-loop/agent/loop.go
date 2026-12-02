package agent

import (
	"fmt"
	"strings"

	"google.golang.org/genai"
)

// DefaultMaxTurns bounds the loop when Input.MaxTurns is unset.
const DefaultMaxTurns = 8

// Stop reasons.
const (
	StopAnswered = "answered"
	StopMaxTurns = "max_turns"
)

// Run is the agent loop: model → tools → model, until the model answers
// without calling a tool. It runs inside the engine's workflow, so it must be
// deterministic: everything that talks to the outside world goes through rt,
// and the loop only reads what rt returned.
func Run(rt Runtime, in Input) (Report, error) {
	maxTurns := in.MaxTurns
	if maxTurns <= 0 {
		maxTurns = DefaultMaxTurns
	}
	rep := Report{RunID: rt.RunID(), Stop: StopMaxTurns}
	history := []*genai.Content{genai.NewContentFromText(incidentPrompt(in.Incident), genai.RoleUser)}
	restarts := 0

	for turn := 1; turn <= maxTurns; turn++ {
		mt, err := rt.CallModel(turn, history)
		if err != nil {
			return rep, fmt.Errorf("model turn %d: %w", turn, err)
		}
		rep.Turns, rep.Tokens = turn, rep.Tokens+mt.Tokens
		if mt.Content == nil {
			mt.Content = &genai.Content{Role: genai.RoleModel}
		}
		history = append(history, mt.Content)

		calls := functionCalls(turn, mt.Content)
		if len(calls) == 0 {
			rep.Stop, rep.Answer = StopAnswered, text(mt.Content)
			return rep, nil
		}

		parts := make([]*genai.Part, 0, len(calls))
		for _, c := range calls {
			out, action, err := runCall(rt, c, &restarts)
			if err != nil {
				return rep, fmt.Errorf("turn %d, %s: %w", turn, c.Name, err)
			}
			if action != "" {
				rep.Actions = append(rep.Actions, action)
			}
			p := genai.NewPartFromFunctionResponse(c.Name, out)
			p.FunctionResponse.ID = c.ID
			parts = append(parts, p)
		}
		history = append(history, &genai.Content{Role: genai.RoleUser, Parts: parts})
	}
	return rep, nil
}

// runCall executes one tool call. Write tools wait for a human first; a
// rejected or timed-out approval goes back to the model as the tool result,
// so the model can propose something else.
func runCall(rt Runtime, c ToolCall, restarts *int) (map[string]any, string, error) {
	if !knownTool(c.Name) {
		return map[string]any{"error": "unknown tool " + c.Name}, "", nil
	}
	if !requiresApproval(c.Name) {
		res, err := rt.CallTool(c)
		return res.Output, "", err
	}

	// One restart per run. It keeps the approval flow to a single decision
	// and stops a confused model from restarting a service in a loop.
	if *restarts >= 1 {
		return map[string]any{"error": "restart already attempted in this run"}, "", nil
	}
	*restarts++

	ap, err := rt.WaitApproval(ApprovalRequest{Call: c})
	if err != nil {
		return nil, "", fmt.Errorf("waiting for approval: %w", err)
	}
	if !ap.Approved {
		reason := "rejected by " + ap.By
		if ap.TimedOut {
			reason = "approval timed out"
		}
		return map[string]any{"error": reason, "comment": ap.Comment}, fmt.Sprintf("%s %v: %s", c.Name, c.Args["service"], reason), nil
	}
	res, err := rt.CallTool(c)
	if err != nil {
		return nil, "", err
	}
	return res.Output, fmt.Sprintf("%s %v: approved by %s", c.Name, c.Args["service"], ap.By), nil
}

func incidentPrompt(incident string) string {
	return "Incident: " + incident + "\n" +
		"Find the cause with the read-only tools first. If a restart would mitigate it, " +
		"call restart_service once; a human approves it before it runs. " +
		"Finish with a short summary of cause and action."
}

// functionCalls extracts the tool calls of a model reply. Gemini may leave
// the call ID empty, so a deterministic ID is filled in from the turn and the
// position. The reply is persisted by the engine before this runs, so the ID
// is the same on every replay.
func functionCalls(turn int, c *genai.Content) []ToolCall {
	var calls []ToolCall
	for _, p := range c.Parts {
		if p == nil || p.FunctionCall == nil {
			continue
		}
		id := p.FunctionCall.ID
		if id == "" {
			id = fmt.Sprintf("t%d-c%d", turn, len(calls)+1)
		}
		calls = append(calls, ToolCall{ID: id, Name: p.FunctionCall.Name, Args: p.FunctionCall.Args})
	}
	return calls
}

func text(c *genai.Content) string {
	var sb strings.Builder
	for _, p := range c.Parts {
		if p != nil && p.Text != "" {
			sb.WriteString(p.Text)
		}
	}
	return strings.TrimSpace(sb.String())
}
