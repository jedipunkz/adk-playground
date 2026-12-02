package agent

import (
	"context"
	"fmt"
	"iter"
	"log"
	"strings"
	"time"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/genai"
)

const geminiModel = "gemini-flash-latest"

// NewModel returns Gemini when apiKey is set and the scripted stub otherwise.
// Both are ADK model.LLM values, so the loop does not care which it gets.
func NewModel(ctx context.Context, apiKey string) (model.LLM, error) {
	if apiKey == "" {
		log.Print("GOOGLE_API_KEY is not set: using the stub model")
		return stubModel{}, nil
	}
	return gemini.NewModel(ctx, geminiModel, &genai.ClientConfig{APIKey: apiKey})
}

// generate makes one model call and records it in the ledger. It is the body
// of the engines' model steps.
func generate(ctx context.Context, llm model.LLM, history []*genai.Content) (ModelTurn, error) {
	req := &model.LLMRequest{
		Model:    llm.Name(),
		Contents: history,
		Config: &genai.GenerateContentConfig{
			Tools: toolDeclarations(),
			SystemInstruction: genai.NewContentFromText(
				"You are an SRE agent investigating a production incident.", genai.RoleUser),
		},
	}
	var turn ModelTurn
	for resp, err := range llm.GenerateContent(ctx, req, false) {
		if err != nil {
			return ModelTurn{}, err
		}
		if resp.Content != nil {
			turn.Content = resp.Content
		}
		if resp.UsageMetadata != nil {
			turn.Tokens = resp.UsageMetadata.TotalTokenCount
		}
	}
	if turn.Content == nil {
		return ModelTurn{}, fmt.Errorf("model returned no content")
	}
	return turn, nil
}

// stubTokensPerCall is the usage every stub reply reports.
const stubTokensPerCall = 1200

// stubModel replays a fixed investigation: metrics, logs, deploys, then a
// restart, then a summary. It decides by counting the tool results already
// in the history, so it gives the same answer for the same history.
type stubModel struct{}

func (stubModel) Name() string { return "stub-sre-agent" }

func (stubModel) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		yield(stubReply(req.Contents), nil)
	}
}

func stubReply(history []*genai.Content) *model.LLMResponse {
	responses := functionResponses(history)
	plan := []struct {
		name string
		args map[string]any
	}{
		{ToolMetrics, map[string]any{"service": "checkout-api"}},
		{ToolLogs, map[string]any{"service": "checkout-api"}},
		{ToolDeploys, map[string]any{"service": "checkout-api"}},
		{ToolRestart, map[string]any{"service": "checkout-api", "reason": "drain exhausted DB connections until v1.42 is rolled back"}},
	}
	if n := len(responses); n < len(plan) {
		p := genai.NewPartFromFunctionCall(plan[n].name, plan[n].args)
		p.FunctionCall.ID = fmt.Sprintf("call-%d", n+1)
		return stubResponse(&genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{p}})
	}

	action := "checkout-api was restarted to drain the exhausted connections"
	if last := responses[len(responses)-1].Response; last["error"] != nil {
		action = fmt.Sprintf("the restart did not run (%v), so roll back v1.42 instead", last["error"])
	}
	summary := strings.Join([]string{
		"Cause: v1.42 (10:00) lowered DB_POOL_SIZE from 50 to 20; payments-db refuses connections and checkout-api errors at 18% since 10:07.",
		"Action: " + action + ".",
	}, "\n")
	return stubResponse(genai.NewContentFromText(summary, genai.RoleModel))
}

func stubResponse(c *genai.Content) *model.LLMResponse {
	return &model.LLMResponse{
		Content:       c,
		UsageMetadata: &genai.GenerateContentResponseUsageMetadata{TotalTokenCount: stubTokensPerCall},
		TurnComplete:  true,
	}
}

func functionResponses(history []*genai.Content) []*genai.FunctionResponse {
	var out []*genai.FunctionResponse
	for _, c := range history {
		if c == nil {
			continue
		}
		for _, p := range c.Parts {
			if p != nil && p.FunctionResponse != nil {
				out = append(out, p.FunctionResponse)
			}
		}
	}
	return out
}

// Steps bundles what the engines' step bodies need. Engines call Model and
// Tool inside their durable step primitive and never call the model or the
// tools any other way.
type Steps struct {
	LLM    model.LLM
	Tools  Tools
	Ledger *Ledger
	// ModelDelay simulates model latency, leaving time to kill the worker
	// mid-call.
	ModelDelay time.Duration
}

// Model runs one model call for runID and records it in the ledger.
func (s *Steps) Model(ctx context.Context, runID string, turn int, history []*genai.Content) (ModelTurn, error) {
	if err := s.Ledger.Append(Entry{Run: runID, Kind: KindModel, Name: s.LLM.Name(), Turn: turn}); err != nil {
		return ModelTurn{}, err
	}
	if err := sleep(ctx, s.ModelDelay); err != nil {
		return ModelTurn{}, err
	}
	mt, err := generate(ctx, s.LLM, history)
	if err != nil {
		return ModelTurn{}, err
	}
	// The model has answered (and been paid for) but the engine has not
	// recorded the answer yet.
	crashAt(runID, fmt.Sprintf("model-%d", turn))
	return mt, nil
}

// Tool runs one tool call for runID.
func (s *Steps) Tool(ctx context.Context, runID string, c ToolCall) (ToolResult, error) {
	return s.Tools.Execute(ctx, runID, c)
}
