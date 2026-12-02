package agent

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Entry kinds.
const (
	KindModel   = "model"   // a real model call
	KindTool    = "tool"    // a real read-only tool execution
	KindRestart = "restart" // a real restart: the side effect
	KindDedup   = "dedup"   // a restart answered from its idempotency key
)

// Entry is one thing that really happened outside the engine. The engines
// keep their own history; the ledger is the independent witness that shows
// whether a step ran once or twice.
type Entry struct {
	Time   time.Time `json:"time"`
	Engine string    `json:"engine"`
	Run    string    `json:"run"`
	Kind   string    `json:"kind"`
	Name   string    `json:"name,omitempty"`
	Turn   int       `json:"turn,omitempty"`
	Key    string    `json:"key,omitempty"`
	PID    int       `json:"pid"`
}

// Ledger is an append-only JSONL file. It outlives the worker process, which
// is the point: after kill -9 it still says what ran before the crash.
type Ledger struct {
	path   string
	engine string
	mu     sync.Mutex
}

// OpenLedger returns the ledger in dir, creating dir if needed.
func OpenLedger(dir, engine string) (*Ledger, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("creating state dir: %w", err)
	}
	return &Ledger{path: filepath.Join(dir, "ledger.jsonl"), engine: engine}, nil
}

// Path returns the ledger file path.
func (l *Ledger) Path() string { return l.path }

// Append writes e. Each entry is a single write on an O_APPEND file, so it is
// either fully on disk or absent when the process is killed.
func (l *Ledger) Append(e Entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	e.Time, e.Engine, e.PID = time.Now().UTC(), l.engine, os.Getpid()
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
	if err != nil {
		return fmt.Errorf("opening ledger: %w", err)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		return fmt.Errorf("writing ledger: %w", err)
	}
	return f.Close()
}

// Find returns the first entry of kind with key.
func (l *Ledger) Find(kind, key string) (Entry, bool, error) {
	entries, err := l.Entries("")
	if err != nil {
		return Entry{}, false, err
	}
	for _, e := range entries {
		if e.Kind == kind && e.Key == key {
			return e, true, nil
		}
	}
	return Entry{}, false, nil
}

// Entries returns the entries of run, or all entries when run is empty.
func (l *Ledger) Entries(run string) ([]Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.Open(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("opening ledger: %w", err)
	}
	defer f.Close()

	var out []Entry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("parsing ledger line: %w", err)
		}
		if run == "" || e.Run == run {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}
