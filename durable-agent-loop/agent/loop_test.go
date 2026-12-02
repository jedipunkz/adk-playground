package agent

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/genai"
)

// directRuntime runs every step immediately, with no durability. It is what
// the loop looks like without an engine.
type directRuntime struct {
	t        *testing.T
	steps    *Steps
	approval Approval
	asked    int
}

func (d *directRuntime) RunID() string { return "test-run" }

func (d *directRuntime) CallModel(turn int, h []*genai.Content) (ModelTurn, error) {
	return d.steps.Model(context.Background(), d.RunID(), turn, h)
}

func (d *directRuntime) CallTool(c ToolCall) (ToolResult, error) {
	return d.steps.Tool(context.Background(), d.RunID(), c)
}

func (d *directRuntime) WaitApproval(ApprovalRequest) (Approval, error) {
	d.asked++
	return d.approval, nil
}

func newTestSteps(t *testing.T) *Steps {
	t.Helper()
	l, err := OpenLedger(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	return &Steps{LLM: stubModel{}, Ledger: l, Tools: Tools{Ledger: l, Idempotency: true}}
}

func count(t *testing.T, l *Ledger, kind string) int {
	t.Helper()
	es, err := l.Entries("")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range es {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func TestRunApproved(t *testing.T) {
	s := newTestSteps(t)
	rt := &directRuntime{t: t, steps: s, approval: Approval{Approved: true, By: "alice"}}

	rep, err := Run(rt, Input{Incident: "checkout-api 5xx"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Stop != StopAnswered || rep.Turns != 5 {
		t.Fatalf("stop=%s turns=%d, want answered after 5 turns", rep.Stop, rep.Turns)
	}
	if rt.asked != 1 {
		t.Errorf("approval asked %d times, want 1", rt.asked)
	}
	if got := count(t, s.Ledger, KindRestart); got != 1 {
		t.Errorf("restarts = %d, want 1", got)
	}
	if got := count(t, s.Ledger, KindModel); got != 5 {
		t.Errorf("model calls = %d, want 5", got)
	}
	if !strings.Contains(rep.Answer, "restarted") {
		t.Errorf("answer does not mention the restart: %q", rep.Answer)
	}
}

func TestRunRejected(t *testing.T) {
	s := newTestSteps(t)
	rt := &directRuntime{t: t, steps: s, approval: Approval{Approved: false, By: "bob"}}

	rep, err := Run(rt, Input{Incident: "checkout-api 5xx"})
	if err != nil {
		t.Fatal(err)
	}
	if got := count(t, s.Ledger, KindRestart); got != 0 {
		t.Errorf("restarts = %d, want 0 after rejection", got)
	}
	if !strings.Contains(rep.Answer, "roll back") {
		t.Errorf("answer should fall back to a rollback: %q", rep.Answer)
	}
}

// TestRestartIdempotency replays the restart step with the same call, which
// is what an engine does when the worker dies after the side effect.
func TestRestartIdempotency(t *testing.T) {
	call := ToolCall{ID: "call-4", Name: ToolRestart, Args: map[string]any{"service": "checkout-api"}}

	for _, tc := range []struct {
		name         string
		idempotency  bool
		wantRestarts int
	}{
		{"with key", true, 1},
		{"without key", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestSteps(t)
			s.Tools.Idempotency = tc.idempotency
			for range 2 {
				if _, err := s.Tool(context.Background(), "run-1", call); err != nil {
					t.Fatal(err)
				}
			}
			if got := count(t, s.Ledger, KindRestart); got != tc.wantRestarts {
				t.Errorf("restarts = %d, want %d", got, tc.wantRestarts)
			}
		})
	}
}

func TestFunctionCallsFillsMissingIDs(t *testing.T) {
	c := &genai.Content{Parts: []*genai.Part{
		genai.NewPartFromFunctionCall(ToolMetrics, nil),
		genai.NewPartFromFunctionCall(ToolLogs, nil),
	}}
	calls := functionCalls(3, c)
	if calls[0].ID != "t3-c1" || calls[1].ID != "t3-c2" {
		t.Errorf("ids = %q, %q", calls[0].ID, calls[1].ID)
	}
}
