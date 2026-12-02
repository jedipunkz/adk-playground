package agent

import (
	"context"
	"fmt"
	"os"
	"time"
)

// Environment variables shared by the three engines.
const (
	EnvStateDir        = "STATE_DIR"        // ledger and crash markers (default ./state)
	EnvModelDelay      = "MODEL_DELAY"      // default 2s
	EnvToolDelay       = "TOOL_DELAY"       // default 1s
	EnvCrashAt         = "CRASH_AT"         // model-<turn> | tool-<name> | after-restart
	EnvIdempotency     = "IDEMPOTENCY"      // "off" disables restart deduplication
	EnvApprovalTimeout = "APPROVAL_TIMEOUT" // default 24h
)

// ApprovalTimeout returns how long a run waits for a human before treating
// the request as rejected.
func ApprovalTimeout() (time.Duration, error) {
	return durationEnv(EnvApprovalTimeout, 24*time.Hour)
}

// NewSteps builds the step bodies from the environment. engine names the
// caller in the ledger.
func NewSteps(ctx context.Context, engine string) (*Steps, error) {
	dir := os.Getenv(EnvStateDir)
	if dir == "" {
		dir = "state"
	}
	ledger, err := OpenLedger(dir, engine)
	if err != nil {
		return nil, err
	}
	modelDelay, err := durationEnv(EnvModelDelay, 2*time.Second)
	if err != nil {
		return nil, err
	}
	toolDelay, err := durationEnv(EnvToolDelay, time.Second)
	if err != nil {
		return nil, err
	}
	llm, err := NewModel(ctx, os.Getenv("GOOGLE_API_KEY"))
	if err != nil {
		return nil, fmt.Errorf("creating model: %w", err)
	}
	crash.point, crash.dir = os.Getenv(EnvCrashAt), dir

	return &Steps{
		LLM:        llm,
		Ledger:     ledger,
		ModelDelay: modelDelay,
		Tools: Tools{
			Ledger:      ledger,
			Delay:       toolDelay,
			Idempotency: os.Getenv(EnvIdempotency) != "off",
		},
	}, nil
}

func durationEnv(name string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return d, nil
}
