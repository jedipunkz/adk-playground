// Package agent holds the part of the sample that does not depend on a
// durable execution engine: the agent loop, the model, the tools and the
// ledger that records what really ran.
//
// Each engine (temporal/, restate/, dbos/) only implements [Runtime]: it
// decides how a model call, a tool call and a human approval are made
// durable. The loop itself is the same Go code for all three.
package agent

import (
	"time"

	"google.golang.org/genai"
)

// Input starts one agent run. The run ID is the engine's workflow ID; it
// names the run in the ledger and prefixes every idempotency key.
type Input struct {
	Incident string `json:"incident"`
	MaxTurns int    `json:"max_turns,omitempty"`
	// ApprovalTimeout is part of the input, not read from the environment
	// inside the workflow, because workflow code must give the same result
	// when it is replayed in another process.
	ApprovalTimeout time.Duration `json:"approval_timeout"`
}

// ModelTurn is what a model step returns and what the engine persists.
// The whole reply is kept, because replaying the loop needs it verbatim:
// calling the model again would give a different answer.
type ModelTurn struct {
	Content *genai.Content `json:"content"`
	Tokens  int32          `json:"tokens"`
}

// ToolCall is one function call taken from a model reply. ID is stable
// across replays (it is part of the persisted reply), so it is safe to build
// idempotency keys from it.
type ToolCall struct {
	ID   string         `json:"id"`
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// ToolResult is what a tool step returns.
type ToolResult struct {
	Output map[string]any `json:"output"`
}

// ApprovalRequest describes the call a human is asked to approve.
type ApprovalRequest struct {
	Call ToolCall `json:"call"`
}

// Approval is the human's answer, delivered as a Temporal signal, a Restate
// durable promise or a DBOS message.
type Approval struct {
	Approved bool   `json:"approved"`
	By       string `json:"by,omitempty"`
	Comment  string `json:"comment,omitempty"`
	// TimedOut is set by the runtime, not the human, when nobody answered.
	TimedOut bool `json:"timed_out,omitempty"`
}

// Report is the result of a run.
type Report struct {
	RunID   string   `json:"run_id"`
	Turns   int      `json:"turns"`
	Stop    string   `json:"stop"`
	Answer  string   `json:"answer"`
	Tokens  int32    `json:"tokens"`
	Actions []string `json:"actions,omitempty"`
}

// Runtime is the only thing an engine implements. Every method must be
// durable: once it has returned for a given run, a restarted process must
// get the same value back without doing the work again.
type Runtime interface {
	RunID() string
	CallModel(turn int, history []*genai.Content) (ModelTurn, error)
	CallTool(call ToolCall) (ToolResult, error)
	WaitApproval(req ApprovalRequest) (Approval, error)
}
