// Command dbos runs the agent loop as a DBOS workflow.
//
// DBOS is a library, not a server: the worker checkpoints each step's result
// into PostgreSQL in the same process. When a worker starts, it looks for
// workflows it left PENDING and runs them again from the top, returning the
// checkpointed result for every step that already completed.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	// Lets DBOS_SYSTEM_DATABASE_URL be sqlite:<file> as well as postgres://.
	_ "github.com/dbos-inc/dbos-transact-golang/dbos/driver/sqlite"
	"google.golang.org/genai"

	"github.com/jedipunkz/adk-playground/durable-agent-loop/agent"
	"github.com/jedipunkz/adk-playground/durable-agent-loop/internal/cli"
)

const (
	appName      = "durable-agent-loop"
	workflowName = "IncidentAgent"
	queueName    = "agent"
	topic        = "approval"
	// appVersion is pinned. By default DBOS derives the version from a hash
	// of the binary and only recovers workflows of its own version, so any
	// rebuild (even adding a log line) would leave runs in flight PENDING
	// forever. Pinning it means you own compatibility: change the step
	// sequence and an old run replays against the wrong steps.
	appVersion = "v1"
)

func main() {
	a := cli.Parse("dbos")
	ctx := context.Background()
	dbURL := os.Getenv("DBOS_SYSTEM_DATABASE_URL")
	if dbURL == "" {
		cli.Fatal(errors.New("DBOS_SYSTEM_DATABASE_URL is not set"))
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))

	if a.Cmd == "worker" {
		if err := runWorker(ctx, dbURL); err != nil {
			cli.Fatal(err)
		}
		return
	}

	c, err := dbos.NewClient(ctx, dbos.ClientConfig{DatabaseURL: dbURL, AppName: appName, Logger: logger})
	if err != nil {
		cli.Fatal(err)
	}
	defer dbos.Shutdown(c, 5*time.Second)

	switch a.Cmd {
	case "start":
		in, err := a.Input()
		if err != nil {
			cli.Fatal(err)
		}
		h, err := dbos.Enqueue[agent.Report](c, queueName, workflowName, in,
			dbos.WithEnqueueWorkflowID(a.ID), dbos.WithEnqueueApplicationVersion(appVersion))
		if err != nil {
			cli.Fatal(err)
		}
		fmt.Printf("enqueued workflow %s\n", h.GetWorkflowID())
	case "approve":
		if err := dbos.Send(c, a.ID, a.Approval(), topic); err != nil {
			cli.Fatal(err)
		}
		fmt.Printf("sent %q message to %s\n", topic, a.ID)
	case "result":
		h, err := dbos.RetrieveWorkflow[agent.Report](c, a.ID)
		if err != nil {
			cli.Fatal(err)
		}
		rep, err := h.GetResult()
		if err != nil {
			cli.Fatal(err)
		}
		cli.PrintReport(rep)
	}
}

func runWorker(ctx context.Context, dbURL string) error {
	steps, err := agent.NewSteps(ctx, "dbos")
	if err != nil {
		return err
	}
	dctx, err := dbos.NewContext(ctx, dbos.Config{
		AppName:            appName,
		DatabaseURL:        dbURL,
		ApplicationVersion: appVersion,
	})
	if err != nil {
		return err
	}
	w := &workflowImpl{steps: steps}
	dbos.RegisterWorkflow(dctx, w.Run, dbos.WithWorkflowName(workflowName))
	if _, err := dbos.RegisterQueue(dctx, queueName); err != nil {
		return err
	}
	// Launch recovers this executor's PENDING workflows before returning.
	if err := dbos.Launch(dctx); err != nil {
		return err
	}
	defer dbos.Shutdown(dctx, 5*time.Second)
	fmt.Println("worker launched; waiting for workflows")

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	return nil
}

type workflowImpl struct{ steps *agent.Steps }

func (w *workflowImpl) Run(ctx dbos.Context, in agent.Input) (agent.Report, error) {
	id, err := dbos.GetWorkflowID(ctx)
	if err != nil {
		return agent.Report{}, err
	}
	return agent.Run(&runtime{ctx: ctx, steps: w.steps, runID: id, approvalTimeout: in.ApprovalTimeout}, in)
}

type runtime struct {
	ctx             dbos.Context
	steps           *agent.Steps
	runID           string
	approvalTimeout time.Duration
}

func (r *runtime) RunID() string { return r.runID }

func (r *runtime) CallModel(turn int, history []*genai.Content) (agent.ModelTurn, error) {
	return dbos.RunAsStep(r.ctx, func(ctx context.Context) (agent.ModelTurn, error) {
		return r.steps.Model(ctx, r.runID, turn, history)
	}, dbos.WithStepName(fmt.Sprintf("model-%d", turn)), dbos.WithStepMaxRetries(3))
}

func (r *runtime) CallTool(c agent.ToolCall) (agent.ToolResult, error) {
	return dbos.RunAsStep(r.ctx, func(ctx context.Context) (agent.ToolResult, error) {
		return r.steps.Tool(ctx, r.runID, c)
	}, dbos.WithStepName("tool-"+c.Name), dbos.WithStepMaxRetries(3))
}

// WaitApproval blocks on a message to this workflow. The deadline is
// checkpointed, so a restarted worker waits only for the time that is left.
// Unlike Temporal and Restate, the waiting workflow is held by a live worker
// process (DBOS's suspend mode, which parks it in the database, is an
// enterprise feature).
func (r *runtime) WaitApproval(req agent.ApprovalRequest) (agent.Approval, error) {
	slog.Info("waiting for approval", "run", r.runID, "tool", req.Call.Name, "args", req.Call.Args)
	ap, err := dbos.Recv[agent.Approval](r.ctx, topic, r.approvalTimeout)
	if errors.Is(err, context.DeadlineExceeded) {
		return agent.Approval{TimedOut: true}, nil
	}
	return ap, err
}
