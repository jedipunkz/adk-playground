package agent

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/genai"
)

// Tool names. restart_service is the only one with a side effect.
const (
	ToolMetrics = "query_metrics"
	ToolLogs    = "query_logs"
	ToolDeploys = "list_deploys"
	ToolRestart = "restart_service"
)

func knownTool(name string) bool {
	switch name {
	case ToolMetrics, ToolLogs, ToolDeploys, ToolRestart:
		return true
	}
	return false
}

func requiresApproval(name string) bool { return name == ToolRestart }

// toolDeclarations is what Gemini sees. The stub model ignores it.
func toolDeclarations() []*genai.Tool {
	service := &genai.Schema{
		Type:       genai.TypeObject,
		Properties: map[string]*genai.Schema{"service": {Type: genai.TypeString}},
		Required:   []string{"service"},
	}
	restart := &genai.Schema{
		Type: genai.TypeObject,
		Properties: map[string]*genai.Schema{
			"service": {Type: genai.TypeString},
			"reason":  {Type: genai.TypeString},
		},
		Required: []string{"service", "reason"},
	}
	return []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{
		{Name: ToolMetrics, Description: "Returns error rate, p99 latency and CPU saturation of a service.", Parameters: service},
		{Name: ToolLogs, Description: "Returns the top error log signatures of a service.", Parameters: service},
		{Name: ToolDeploys, Description: "Lists recent deploys of a service.", Parameters: service},
		{Name: ToolRestart, Description: "Restarts every pod of a service. Mutates production and needs human approval.", Parameters: restart},
	}}}
}

// Tools executes tool calls. It is the body of the engines' tool steps.
type Tools struct {
	Ledger *Ledger
	// Delay simulates a slow backend so there is time to kill the worker
	// while a tool is running.
	Delay time.Duration
	// Idempotency makes restart_service deduplicate on its idempotency key.
	// Turn it off to see what a retried side effect does without it.
	Idempotency bool
}

// Execute runs one tool call for runID. It records every real execution in
// the ledger, so a re-executed step shows up as a second entry.
func (t Tools) Execute(ctx context.Context, runID string, c ToolCall) (ToolResult, error) {
	if err := sleep(ctx, t.Delay); err != nil {
		return ToolResult{}, err
	}
	if c.Name == ToolRestart {
		return t.restart(runID, c)
	}
	if err := t.Ledger.Append(Entry{Run: runID, Kind: KindTool, Name: c.Name, Key: c.ID}); err != nil {
		return ToolResult{}, err
	}
	crashAt(runID, "tool-"+c.Name)

	service, _ := c.Args["service"].(string)
	switch c.Name {
	case ToolMetrics:
		return ToolResult{Output: map[string]any{
			"service": service, "error_rate": 0.18, "latency_p99_ms": 2400, "errors_since": "10:07",
		}}, nil
	case ToolLogs:
		return ToolResult{Output: map[string]any{
			"service": service,
			"top_errors": []any{
				"pq: sorry, too many clients already (payments-db)",
				"context deadline exceeded calling payments-db",
			},
		}}, nil
	case ToolDeploys:
		return ToolResult{Output: map[string]any{
			"service": service,
			"deploys": []any{
				map[string]any{"id": "v1.42", "at": "10:00", "diff": "DB_POOL_SIZE 50 -> 20"},
				map[string]any{"id": "v1.41", "at": "yesterday 15:12", "diff": "copy changes only"},
			},
		}}, nil
	}
	return ToolResult{}, fmt.Errorf("unknown tool %q", c.Name)
}

// IdempotencyKey identifies one logical restart. The run ID and the call ID
// are both stable across replays, so a retried step produces the same key.
func IdempotencyKey(runID string, c ToolCall) string { return runID + "/" + c.ID }

// restart stands in for a deployment controller. Like a real API that takes
// an idempotency key, it remembers the keys it has executed and answers a
// repeated key with the original result instead of restarting again.
func (t Tools) restart(runID string, c ToolCall) (ToolResult, error) {
	key := IdempotencyKey(runID, c)
	service, _ := c.Args["service"].(string)
	if t.Idempotency {
		prev, ok, err := t.Ledger.Find(KindRestart, key)
		if err != nil {
			return ToolResult{}, err
		}
		if ok {
			_ = t.Ledger.Append(Entry{Run: runID, Kind: KindDedup, Name: c.Name, Key: key})
			return ToolResult{Output: map[string]any{
				"service": service, "restarted_at": prev.Time.Format(time.RFC3339), "deduplicated": true,
			}}, nil
		}
	}
	e := Entry{Run: runID, Kind: KindRestart, Name: c.Name, Key: key}
	if err := t.Ledger.Append(e); err != nil {
		return ToolResult{}, err
	}
	// The pods are restarted now, but the engine has not recorded the step
	// result yet. Dying here is the case idempotency keys exist for.
	crashAt(runID, "after-restart")
	return ToolResult{Output: map[string]any{"service": service, "restarted": true}}, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
