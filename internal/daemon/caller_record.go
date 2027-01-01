package daemon

import (
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"time"
)

// The caller record: one daemon log line, written before the handler runs, for
// each local or tunnelled call of a method that changes state or returns a
// secret or a message body. It refuses nothing and stores nothing. It is
// attribution and not a boundary: every local caller runs as the daemon's own
// user.

// recordDecision is a method's answer to "is a call written to the log". The
// zero value is no answer, which the table test refuses.
type recordDecision int

const (
	recordUndecided recordDecision = iota
	recordYes
	recordNo
)

// The classes of caller. "outside" means no pane, no daemon and no marker were
// found on a whole chain. It does not say who the caller is.
const (
	classSeat        = "seat"
	classDaemonChild = "daemon-child"
	classDetached    = "detached"
	classOutside     = "outside"
	classUnknown     = "unknown"
	classTunnel      = "tunnel"
)

// recordValue is what a value from outside the daemon may look like in a line.
// No space, quote or equals sign, so it cannot end its field or start another.
var recordValue = regexp.MustCompile(`^[A-Za-z0-9._/:+-]{1,128}$`)

func safeValue(s string) string {
	if recordValue.MatchString(s) {
		return s
	}
	return "invalid"
}

func writeRecordLine(line string) { log.Print(line) }

// recordCaller writes one line saying which process tree made a call. It takes
// no params, so none can reach the line. A fault here never reaches the
// request.
func (d *Daemon) recordCaller(method string, c caller) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("caller record: method=%s not written: %v", method, r)
		}
	}()
	probe.line("caller: method=" + method + " " + d.callerFields(c))
}

// callerFields classes a caller. A local chain is matched from the caller
// upward and stops at the first answer, so a fault above a pane or the daemon
// does not matter, and one below it leaves the caller unknown.
func (d *Daemon) callerFields(c caller) string {
	if !c.local {
		return "class=" + classTunnel + " key=" + safeValue(c.fingerprint)
	}
	panes := map[int]string{}
	for _, s := range d.store.ListSessions() {
		if s.PaneID != "" && s.PID > 1 {
			panes[s.PID] = s.Key()
		}
	}
	t := c.peer
	self := os.Getpid()
	for _, p := range t.chain {
		if p.pid == self {
			return "class=" + classDaemonChild + processFields(t.chain)
		}
		if key, ok := panes[p.pid]; ok {
			return fmt.Sprintf("class=%s session=%s pane_pid=%d pane_start=%s%s",
				classSeat, safeValue(key), p.pid, stamp(p.start), processFields(t.chain))
		}
	}
	unknown := func(reason string) string {
		return fmt.Sprintf("class=%s reason=%q%s", classUnknown, reason, processFields(t.chain))
	}
	switch {
	case t.why != "":
		return unknown(t.why)
	case len(t.chain) == 0:
		return unknown("caller not read")
	case t.claimUnread:
		return unknown("marker unreadable")
	case t.claim != "":
		return "class=" + classDetached + " claim=" + safeValue(t.claim) + processFields(t.chain)
	}
	return "class=" + classOutside + processFields(t.chain)
}

// processFields is the caller's pid, start and terminal, then each pid of the
// chain with its start. It leads with a space.
func processFields(chain []procInfo) string {
	if len(chain) == 0 {
		return " tty=none"
	}
	self := chain[0]
	tty := "none"
	if self.tty != "" {
		tty = safeValue(self.tty)
	}
	links := make([]string, len(chain))
	for i, p := range chain {
		links[i] = fmt.Sprintf("%d@%s", p.pid, stamp(p.start))
	}
	return fmt.Sprintf(" pid=%d start=%s tty=%s chain=%s", self.pid, stamp(self.start), tty, strings.Join(links, ","))
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
