package agent

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// crash holds the CRASH_AT setting. It is set once by NewSteps.
var crash struct {
	point string
	dir   string
}

// crashAt kills the process with SIGKILL when point matches CRASH_AT. It is
// the scripted version of running kill -9 at an exact moment. A marker file
// makes it fire once per run, so the restarted worker gets past it.
//
// Points: model-<turn>, tool-<name>, after-restart.
func crashAt(runID, point string) {
	if crash.point == "" || crash.point != point {
		return
	}
	marker := filepath.Join(crash.dir, "crashed-"+sanitize(runID)+"-"+point)
	if _, err := os.Stat(marker); err == nil {
		return
	}
	if err := os.WriteFile(marker, nil, 0o640); err != nil {
		log.Printf("CRASH_AT: cannot write marker, not crashing: %v", err)
		return
	}
	log.Printf("CRASH_AT=%s: sending SIGKILL to pid %d", point, os.Getpid())
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {} // SIGKILL is not deliverable to a handler; wait for it.
}

func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		}
		return '_'
	}, s)
}
