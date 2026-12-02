package agent

import (
	"fmt"
	"strings"
)

// Summarize renders the ledger entries of one run: every real execution in
// order, with repeats marked. A repeat is a step the engine ran again
// because its result was not recorded before the process died.
func Summarize(run string, entries []Entry) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "run %s\n", run)
	if len(entries) == 0 {
		sb.WriteString("  (no entries)\n")
		return sb.String()
	}

	seen := map[string]int{}
	pids := map[int]bool{}
	var models, tools, restarts, dedups, repeats int
	for _, e := range entries {
		id := e.Kind + " " + e.Name
		switch e.Kind {
		case KindModel:
			models++
			id = fmt.Sprintf("model turn %d", e.Turn)
		case KindTool:
			tools++
			id = fmt.Sprintf("tool %s (%s)", e.Name, e.Key)
		case KindRestart:
			restarts++
			id = "restart " + e.Key
		case KindDedup:
			dedups++
			id = "dedup " + e.Key
		}
		seen[id]++
		pids[e.PID] = true
		mark := ""
		if seen[id] > 1 && e.Kind != KindDedup {
			repeats++
			mark = fmt.Sprintf("  <- executed %d times", seen[id])
		}
		fmt.Fprintf(&sb, "  %s pid=%-7d %s%s\n", e.Time.Format("15:04:05.000"), e.PID, id, mark)
	}
	fmt.Fprintf(&sb, "model calls: %d, tool executions: %d, restarts: %d, deduplicated restarts: %d, repeated executions: %d, worker processes: %d\n",
		models, tools, restarts, dedups, repeats, len(pids))
	return sb.String()
}
