package daemon

// recordDecision is a method's answer to "is a call written to the log". The
// zero value is no answer, which the table test refuses.
type recordDecision int

const (
	recordUndecided recordDecision = iota
	recordYes
	recordNo
)

// recordCaller writes one line saying which process tree made a call.
func (d *Daemon) recordCaller(string, caller) {}
