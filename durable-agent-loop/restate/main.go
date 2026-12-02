// Command restate runs the agent loop as a Restate workflow.
//
// The worker is a plain HTTP service. Restate Server calls it, keeps the
// invocation journal and, after a crash, calls it again with the journal:
// completed restate.Run blocks return their journaled result instead of
// running.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"
	"github.com/restatedev/sdk-go/server"
	"google.golang.org/genai"

	"github.com/jedipunkz/adk-playground/durable-agent-loop/agent"
	"github.com/jedipunkz/adk-playground/durable-agent-loop/internal/cli"
)

const (
	serviceName = "IncidentAgent"
	promiseName = "approval"
)

func main() {
	a := cli.Parse("restate", "register")
	ctx := context.Background()
	ingressURL := envOr("RESTATE_INGRESS_URL", "http://127.0.0.1:8080")
	adminURL := envOr("RESTATE_ADMIN_URL", "http://127.0.0.1:9070")
	// The worker listens on loopback only. Restate Server reaches it because
	// compose.yaml runs it with host networking.
	listen := envOr("RESTATE_WORKER_ADDRESS", "127.0.0.1:9080")
	c := ingress.NewClient(ingressURL)

	switch a.Cmd {
	case "worker":
		steps, err := agent.NewSteps(ctx, "restate")
		if err != nil {
			cli.Fatal(err)
		}
		w := &workflowImpl{steps: steps}
		def := restate.NewWorkflow(serviceName).
			Handler("Run", restate.NewWorkflowHandler(w.Run)).
			Handler("Approve", restate.NewWorkflowSharedHandler(w.Approve))
		fmt.Printf("listening on %s\n", listen)
		if err := server.NewRestate().Bind(def).Start(ctx, listen); err != nil {
			cli.Fatal(err)
		}
	case "register":
		if err := register(ctx, adminURL, "http://"+listen); err != nil {
			cli.Fatal(err)
		}
		fmt.Printf("registered http://%s with %s\n", listen, adminURL)
	case "start":
		in, err := a.Input()
		if err != nil {
			cli.Fatal(err)
		}
		res, err := ingress.WorkflowSend[agent.Input](c, serviceName, a.ID, "Run").Send(ctx, in)
		if err != nil {
			cli.Fatal(err)
		}
		fmt.Printf("started workflow %s (invocation %s)\n", a.ID, res.Id())
	case "approve":
		// Send, not Request: Approve is a handler and runs on the worker. A
		// request would block while the worker is down; a send is stored by
		// Restate Server and delivered once the worker is back.
		res, err := ingress.WorkflowSend[agent.Approval](c, serviceName, a.ID, "Approve").Send(ctx, a.Approval())
		if err != nil {
			cli.Fatal(err)
		}
		fmt.Printf("sent Approve to %s (invocation %s); it resolves the %q promise\n", a.ID, res.Id(), promiseName)
	case "result":
		rep, err := ingress.WorkflowHandle[agent.Report](c, serviceName, a.ID).Attach(ctx)
		if err != nil {
			cli.Fatal(err)
		}
		cli.PrintReport(rep)
	}
}

type workflowImpl struct{ steps *agent.Steps }

// Run is the workflow's main handler. It runs once per workflow ID.
func (w *workflowImpl) Run(ctx restate.WorkflowContext, in agent.Input) (agent.Report, error) {
	rt := &runtime{ctx: ctx, steps: w.steps, runID: restate.Key(ctx), approvalTimeout: in.ApprovalTimeout}
	return agent.Run(rt, in)
}

// Approve resolves the durable promise Run is waiting on. It is a shared
// handler, so it runs while Run is suspended.
func (w *workflowImpl) Approve(ctx restate.WorkflowSharedContext, ap agent.Approval) (restate.Void, error) {
	return restate.Void{}, restate.Promise[agent.Approval](ctx, promiseName).Resolve(ap)
}

type runtime struct {
	ctx             restate.WorkflowContext
	steps           *agent.Steps
	runID           string
	approvalTimeout time.Duration
}

func (r *runtime) RunID() string { return r.runID }

func (r *runtime) CallModel(turn int, history []*genai.Content) (agent.ModelTurn, error) {
	return restate.Run(r.ctx, func(rc restate.RunContext) (agent.ModelTurn, error) {
		return r.steps.Model(rc, r.runID, turn, history)
	}, restate.WithName(fmt.Sprintf("model-%d", turn)))
}

func (r *runtime) CallTool(c agent.ToolCall) (agent.ToolResult, error) {
	return restate.Run(r.ctx, func(rc restate.RunContext) (agent.ToolResult, error) {
		return r.steps.Tool(rc, r.runID, c)
	}, restate.WithName("tool-"+c.Name))
}

// WaitApproval races the durable promise against a durable timer. While it
// waits the invocation is suspended: no worker process is needed, and the
// worker can be restarted any number of times.
func (r *runtime) WaitApproval(req agent.ApprovalRequest) (agent.Approval, error) {
	r.ctx.Log().Info("waiting for approval", "tool", req.Call.Name, "args", req.Call.Args)
	promise := restate.Promise[agent.Approval](r.ctx, promiseName)
	timeout := restate.After(r.ctx, r.approvalTimeout)

	first, err := restate.WaitFirst(r.ctx, promise, timeout)
	if err != nil {
		return agent.Approval{}, err
	}
	if first == timeout {
		return agent.Approval{TimedOut: true}, nil
	}
	return promise.Result()
}

// register tells Restate Server where the worker is, like
// `restate deployments register`. force=true re-registers after code
// changes; fine for a playground, not for production.
func register(ctx context.Context, adminURL, workerURL string) error {
	body, _ := json.Marshal(map[string]any{"uri": workerURL, "force": true})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, adminURL+"/deployments", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var msg bytes.Buffer
		_, _ = msg.ReadFrom(resp.Body)
		return errors.New(resp.Status + ": " + msg.String())
	}
	return nil
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}
