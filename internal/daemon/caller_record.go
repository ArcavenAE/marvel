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
// each local or tunnelled call that reaches a handler whose method table row
// says recordYes. Those are the methods that change state, except heartbeat,
// bus.beat and account.limits, and six that only read: broker.token,
// credential.reveal, bus.audit, capture, logs and file.get. It refuses nothing.

// recordDecision is a method's answer to "is a call written to the log". The
// zero value is no answer, which the table test refuses.
type recordDecision int

const (
	recordUndecided recordDecision = iota
	recordYes
	recordNo
)

// The classes of caller. A pane or the daemon is looked for at the caller and
// at each parent of it. "outside" means no pane, no daemon and no marker were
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
	// A pid can be used again, so a row may be stale and hold the same pid as
	// a live one. noPID holds the names of sessions that cannot be matched.
	type pane struct{ key, start string }
	panes, noPID := map[int][]pane{}, map[string]bool{}
	for _, s := range d.store.ListSessions() {
		switch {
		case s.PID <= 1:
			noPID[s.Name] = true
		case s.PaneID != "":
			panes[s.PID] = append(panes[s.PID], pane{s.Key(), s.PanePIDStart})
		}
	}
	t := c.peer
	unknown := func(reason string) string {
		claim := ""
		if t.claim != "" {
			claim = " claim=" + safeValue(t.claim)
		}
		return fmt.Sprintf("class=%s reason=%q%s%s", classUnknown, reason, claim, processFields(t.chain))
	}
	// A daemon that is pid 1, as in a container, is on every whole chain, so
	// every caller below no pane is its child.
	self := os.Getpid()
	for _, p := range t.chain {
		if p.pid == self {
			return "class=" + classDaemonChild + processFields(t.chain)
		}
		rows, ok := panes[p.pid]
		if !ok {
			continue
		}
		var matched []string
		for _, r := range rows {
			if r.start != "" && r.start == p.started {
				matched = append(matched, r.key)
			}
		}
		switch len(matched) {
		case 0:
			return unknown("a pane's process is not the one recorded")
		case 1:
			return fmt.Sprintf("class=%s session=%s pane_pid=%d pane_start=%s%s",
				classSeat, safeValue(matched[0]), p.pid, stamp(p.start), processFields(t.chain))
		}
		return unknown("more than one session matches")
	}
	switch {
	case t.why != "":
		return unknown(t.why)
	case len(t.chain) == 0:
		return unknown("caller not read")
	case t.claimEmpty:
		return unknown("environment empty")
	case t.claimUnread:
		return unknown("marker unreadable")
	case t.claim != "" && noPID[t.claim]:
		return unknown("a session's pane pid is not recorded")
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
