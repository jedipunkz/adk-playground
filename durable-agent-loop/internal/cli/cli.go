// Package cli is the command line shared by the three engine binaries, so
// that every engine is driven with the same commands:
//
//	worker                      run the agent loop (kill -9 this one)
//	start   -id ID [-incident]  start a run
//	approve -id ID [-reject]    answer the approval request of a run
//	result  -id ID              wait for a run and print its report
package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"

	"github.com/jedipunkz/adk-playground/durable-agent-loop/agent"
)

// Args is the parsed command line.
type Args struct {
	Cmd      string
	ID       string
	Incident string
	By       string
	Comment  string
	Reject   bool
}

const defaultIncident = "checkout-api returns 5xx for 18% of requests since 10:07"

// Parse reads os.Args. extra lists engine-specific commands (e.g. Restate's
// register).
func Parse(engine string, extra ...string) Args {
	cmds := append([]string{"worker", "start", "approve", "result"}, extra...)
	usage := func() {
		fmt.Fprintf(os.Stderr, "usage: %s <%v> [flags]\n", engine, cmds)
		os.Exit(2)
	}
	if len(os.Args) < 2 || !slices.Contains(cmds, os.Args[1]) {
		usage()
	}
	a := Args{Cmd: os.Args[1]}
	fs := flag.NewFlagSet(a.Cmd, flag.ExitOnError)
	fs.StringVar(&a.ID, "id", "", "run (workflow) ID")
	fs.StringVar(&a.Incident, "incident", defaultIncident, "incident description (start)")
	fs.StringVar(&a.By, "by", os.Getenv("USER"), "approver name (approve)")
	fs.StringVar(&a.Comment, "comment", "", "approval comment (approve)")
	fs.BoolVar(&a.Reject, "reject", false, "reject instead of approve (approve)")
	_ = fs.Parse(os.Args[2:])
	needsID := a.Cmd == "start" || a.Cmd == "approve" || a.Cmd == "result"
	if needsID && a.ID == "" {
		fmt.Fprintf(os.Stderr, "%s: -id is required\n", a.Cmd)
		os.Exit(2)
	}
	return a
}

// Input builds the run input for start.
func (a Args) Input() (agent.Input, error) {
	timeout, err := agent.ApprovalTimeout()
	if err != nil {
		return agent.Input{}, err
	}
	return agent.Input{Incident: a.Incident, ApprovalTimeout: timeout}, nil
}

// Approval builds the answer for approve.
func (a Args) Approval() agent.Approval {
	return agent.Approval{Approved: !a.Reject, By: a.By, Comment: a.Comment}
}

// PrintReport writes rep as indented JSON.
func PrintReport(rep agent.Report) {
	b, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(b))
}

// Fatal prints err and exits.
func Fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
