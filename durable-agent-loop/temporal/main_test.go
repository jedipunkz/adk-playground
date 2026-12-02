package main

import (
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"

	"github.com/jedipunkz/adk-playground/durable-agent-loop/agent"
)

func TestIncidentAgentWorkflow(t *testing.T) {
	for _, tc := range []struct {
		name     string
		signal   *agent.Approval // nil: nobody answers
		wantText string
		want     int // restarts
	}{
		{"approved", &agent.Approval{Approved: true, By: "alice"}, "restarted", 1},
		{"rejected", &agent.Approval{Approved: false, By: "bob"}, "roll back", 0},
		{"timed out", nil, "approval timed out", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(agent.EnvStateDir, t.TempDir())
			t.Setenv(agent.EnvModelDelay, "0s")
			t.Setenv(agent.EnvToolDelay, "0s")
			t.Setenv("GOOGLE_API_KEY", "")
			steps, err := agent.NewSteps(t.Context(), "temporal-test")
			if err != nil {
				t.Fatal(err)
			}

			var s testsuite.WorkflowTestSuite
			env := s.NewTestWorkflowEnvironment()
			env.RegisterActivity(&Activities{steps: steps})
			if tc.signal != nil {
				// The test environment skips time, so "an hour later" is instant.
				env.RegisterDelayedCallback(func() {
					env.SignalWorkflow(signalName, *tc.signal)
				}, time.Hour)
			}
			env.ExecuteWorkflow(IncidentAgent, agent.Input{Incident: "test", ApprovalTimeout: 24 * time.Hour})

			if err := env.GetWorkflowError(); err != nil {
				t.Fatal(err)
			}
			var rep agent.Report
			if err := env.GetWorkflowResult(&rep); err != nil {
				t.Fatal(err)
			}
			if rep.Stop != agent.StopAnswered {
				t.Fatalf("stop = %s", rep.Stop)
			}
			if !strings.Contains(rep.Answer, tc.wantText) {
				t.Errorf("answer %q does not contain %q", rep.Answer, tc.wantText)
			}
			es, err := steps.Ledger.Entries("")
			if err != nil {
				t.Fatal(err)
			}
			restarts := 0
			for _, e := range es {
				if e.Kind == agent.KindRestart {
					restarts++
				}
			}
			if restarts != tc.want {
				t.Errorf("restarts = %d, want %d", restarts, tc.want)
			}
		})
	}
}
