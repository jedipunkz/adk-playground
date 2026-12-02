// Command temporal runs the agent loop as a Temporal workflow.
//
// The loop is workflow code and is replayed from the event history after a
// crash. Model and tool calls are activities: their results are events in
// that history, so a replay reads them instead of calling again.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/genai"

	"github.com/jedipunkz/adk-playground/durable-agent-loop/agent"
	"github.com/jedipunkz/adk-playground/durable-agent-loop/internal/cli"
)

const (
	taskQueue    = "durable-agent-loop"
	workflowName = "IncidentAgent"
	signalName   = "approval"
)

func main() {
	a := cli.Parse("temporal")
	ctx := context.Background()

	addr := os.Getenv("TEMPORAL_ADDRESS")
	if addr == "" {
		addr = "127.0.0.1:7233"
	}
	c, err := client.Dial(client.Options{HostPort: addr})
	if err != nil {
		cli.Fatal(fmt.Errorf("connecting to Temporal at %s: %w", addr, err))
	}
	defer c.Close()

	switch a.Cmd {
	case "worker":
		steps, err := agent.NewSteps(ctx, "temporal")
		if err != nil {
			cli.Fatal(err)
		}
		w := worker.New(c, taskQueue, worker.Options{})
		w.RegisterWorkflowWithOptions(IncidentAgent, workflow.RegisterOptions{Name: workflowName})
		w.RegisterActivity(&Activities{steps: steps})
		if err := w.Run(worker.InterruptCh()); err != nil {
			cli.Fatal(err)
		}
	case "start":
		in, err := a.Input()
		if err != nil {
			cli.Fatal(err)
		}
		run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: a.ID, TaskQueue: taskQueue}, workflowName, in)
		if err != nil {
			cli.Fatal(err)
		}
		fmt.Printf("started workflow %s (run %s)\n", run.GetID(), run.GetRunID())
	case "approve":
		if err := c.SignalWorkflow(ctx, a.ID, "", signalName, a.Approval()); err != nil {
			cli.Fatal(err)
		}
		fmt.Printf("sent %q signal to %s\n", signalName, a.ID)
	case "result":
		var rep agent.Report
		if err := c.GetWorkflow(ctx, a.ID, "").Get(ctx, &rep); err != nil {
			cli.Fatal(err)
		}
		cli.PrintReport(rep)
	}
}

// IncidentAgent is the workflow. All it does is hand agent.Run a runtime
// backed by activities, a signal and a timer.
func IncidentAgent(ctx workflow.Context, in agent.Input) (agent.Report, error) {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		// A model call can take a while, so the activity heartbeats and a
		// dead worker is detected by the heartbeat timeout, not by waiting
		// out the whole start-to-close timeout.
		StartToCloseTimeout: 2 * time.Minute,
		HeartbeatTimeout:    5 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval: time.Second,
			MaximumAttempts: 5,
		},
	})
	rt := &runtime{ctx: ctx, runID: workflow.GetInfo(ctx).WorkflowExecution.ID, approvalTimeout: in.ApprovalTimeout}
	return agent.Run(rt, in)
}

type runtime struct {
	ctx             workflow.Context
	runID           string
	approvalTimeout time.Duration
}

func (r *runtime) RunID() string { return r.runID }

func (r *runtime) CallModel(turn int, history []*genai.Content) (agent.ModelTurn, error) {
	var mt agent.ModelTurn
	err := workflow.ExecuteActivity(r.ctx, "GenerateTurn", r.runID, turn, history).Get(r.ctx, &mt)
	return mt, err
}

func (r *runtime) CallTool(c agent.ToolCall) (agent.ToolResult, error) {
	var res agent.ToolResult
	err := workflow.ExecuteActivity(r.ctx, "ExecuteTool", r.runID, c).Get(r.ctx, &res)
	return res, err
}

// WaitApproval blocks on the approval signal or a durable timer, whichever
// comes first. Both live on the server: the worker can be down for the whole
// wait and the timer still fires.
func (r *runtime) WaitApproval(req agent.ApprovalRequest) (agent.Approval, error) {
	workflow.GetLogger(r.ctx).Info("waiting for approval", "tool", req.Call.Name, "args", req.Call.Args)

	timerCtx, cancelTimer := workflow.WithCancel(r.ctx)
	defer cancelTimer()

	var ap agent.Approval
	sel := workflow.NewSelector(r.ctx)
	sel.AddReceive(workflow.GetSignalChannel(r.ctx, signalName), func(ch workflow.ReceiveChannel, _ bool) {
		ch.Receive(r.ctx, &ap)
	})
	sel.AddFuture(workflow.NewTimer(timerCtx, r.approvalTimeout), func(workflow.Future) {
		ap = agent.Approval{TimedOut: true}
	})
	sel.Select(r.ctx)
	return ap, nil
}

// Activities are the step bodies. They are the only place the model and the
// tools are called.
type Activities struct{ steps *agent.Steps }

func (a *Activities) GenerateTurn(ctx context.Context, runID string, turn int, history []*genai.Content) (agent.ModelTurn, error) {
	defer heartbeat(ctx)()
	return a.steps.Model(ctx, runID, turn, history)
}

func (a *Activities) ExecuteTool(ctx context.Context, runID string, c agent.ToolCall) (agent.ToolResult, error) {
	defer heartbeat(ctx)()
	return a.steps.Tool(ctx, runID, c)
}

// heartbeat records a heartbeat every second until the returned func is
// called. Without it, a worker killed mid-call is only noticed when
// StartToCloseTimeout expires.
func heartbeat(ctx context.Context) func() {
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	return func() { close(done) }
}
