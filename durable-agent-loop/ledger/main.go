// Command ledger prints what really ran for one run: every model call, tool
// execution and restart, with repeated executions marked.
//
//	go run ./ledger -run temporal-1
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/jedipunkz/adk-playground/durable-agent-loop/agent"
	"github.com/jedipunkz/adk-playground/durable-agent-loop/internal/cli"
)

func main() {
	run := flag.String("run", "", "run (workflow) ID")
	flag.Parse()
	if *run == "" {
		fmt.Fprintln(os.Stderr, "usage: ledger -run ID")
		os.Exit(2)
	}
	dir := os.Getenv(agent.EnvStateDir)
	if dir == "" {
		dir = "state"
	}
	l, err := agent.OpenLedger(dir, "")
	if err != nil {
		cli.Fatal(err)
	}
	entries, err := l.Entries(*run)
	if err != nil {
		cli.Fatal(err)
	}
	fmt.Print(agent.Summarize(*run, entries))
}
