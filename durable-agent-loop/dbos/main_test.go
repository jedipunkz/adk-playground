package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/jedipunkz/adk-playground/durable-agent-loop/agent"
)

// TestIncidentAgentWorkflow runs the workflow on a SQLite system database,
// so it needs no PostgreSQL.
func TestIncidentAgentWorkflow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(agent.EnvStateDir, dir)
	t.Setenv(agent.EnvModelDelay, "0s")
	t.Setenv(agent.EnvToolDelay, "0s")
	t.Setenv("GOOGLE_API_KEY", "")
	steps, err := agent.NewSteps(t.Context(), "dbos-test")
	if err != nil {
		t.Fatal(err)
	}

	dctx, err := dbos.NewContext(t.Context(), dbos.Config{
		AppName:            appName,
		DatabaseURL:        "sqlite:" + filepath.Join(dir, "dbos.db"),
		ApplicationVersion: appVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	w := &workflowImpl{steps: steps}
	dbos.RegisterWorkflow(dctx, w.Run, dbos.WithWorkflowName(workflowName))
	if err := dbos.Launch(dctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbos.Shutdown(dctx, 5*time.Second) })

	h, err := dbos.RunWorkflow(dctx, w.Run, agent.Input{Incident: "test", ApprovalTimeout: time.Minute}, dbos.WithWorkflowID("dbos-test-1"))
	if err != nil {
		t.Fatal(err)
	}
	// Send before the workflow reaches Recv: messages are stored until read.
	if err := dbos.Send(dctx, h.GetWorkflowID(), agent.Approval{Approved: true, By: "alice"}, topic); err != nil {
		t.Fatal(err)
	}
	rep, err := h.GetResult()
	if err != nil {
		t.Fatal(err)
	}
	if rep.Stop != agent.StopAnswered || !strings.Contains(rep.Answer, "restarted") {
		t.Fatalf("unexpected report: %+v", rep)
	}
	es, err := steps.Ledger.Entries("dbos-test-1")
	if err != nil {
		t.Fatal(err)
	}
	restarts := 0
	for _, e := range es {
		if e.Kind == agent.KindRestart {
			restarts++
		}
	}
	if restarts != 1 {
		t.Errorf("restarts = %d, want 1", restarts)
	}
}
