package register

import "time"

// Input is what the builder reads: the seat and the duties its role declares.
// The builder reads values and checks nothing itself.
type Input struct {
	Seat   string
	Duties []string
	// Declared holds what the build declares for the seat's harness. A cell
	// with no value here stays unmeasured.
	Declared Declared
	// ObservedDuties holds the readings the store has for the seat, keyed by
	// full cell name (duty.<name>). Build takes the reading for each duty in
	// Duties and ignores every other key, so a reading for a duty the role no
	// longer declares, or for another cell family, never reaches the row.
	ObservedDuties map[string]Cell
	// Mail is the watcher's reading of the seat's mail; nil leaves the mail
	// cells unmeasured.
	Mail *MailInput
	// Login is the seat's login as the login watch has it; nil leaves the
	// cell unmeasured.
	Login *LoginInput
	// Pane is the listing's answer for the seat's pane; nil, for a seat with
	// no pane, leaves pane.alive unmeasured.
	Pane *PaneInput
	// Held is what the daemon holds on the session record and about its own
	// host.
	Held Held
}

// Declared is the build-derived values of a row (design section 4): the
// harness's composer reader, the interrupt table's two entries and the bus
// publish scope. They are declared, not checked, so each prints as the word
// "declared" and not as a value.
type Declared struct {
	HarnessReader   string
	InterruptKey    string
	EmptyCCExits    string
	BusPublishScope string
	// At is when the build declared them, the declared cells' observed time.
	At time.Time
}

// Build makes the row for a seat. It reads no check, so every cell it makes is
// unmeasured: never observed, with the source that says so. A later step fills
// a cell from its own reading.
func Build(in Input) Row {
	row := Row{
		Seat: in.Seat,
		Role: unmeasured(), Team: unmeasured(), Harness: unmeasured(), Host: unmeasured(),
		Alive: unmeasured(), PaneAlive: unmeasured(),
		HarnessVersion: unmeasured(), HarnessCovered: unmeasured(), HarnessReader: unmeasured(),
		InterruptKey: unmeasured(), EmptyCCExits: unmeasured(), BusPublishScope: unmeasured(),
		MailOldestAge: unmeasured(), MailLastAckAt: unmeasured(), MailSource: unmeasured(),
		LoginState: unmeasured(),
	}
	if in.Mail != nil {
		row.MailOldestAge, row.MailLastAckAt, row.MailSource = MailCells(*in.Mail)
	}
	if in.Login != nil {
		row.LoginState = loginCell(*in.Login)
	}
	if in.Pane != nil {
		row.PaneAlive = paneCell(*in.Pane)
	}
	h := in.Held
	row.Role = heldCell(h.Role, h.Since, sourceSessionStore)
	row.Team = heldCell(h.Team, h.Since, sourceSessionStore)
	row.Harness = heldCell(h.Harness, h.Since, sourceSessionStore)
	row.Host = heldCell(h.Host, h.HostAt, sourceDaemonHost)
	row.HarnessVersion = heldCell(h.Version, h.VersionAt, sourceStatusline)
	row.Alive = aliveCell(h.Beat, h.DaemonStart, h.BeatLapsed)
	row.HarnessReader = in.Declared.cell(in.Declared.HarnessReader)
	row.InterruptKey = in.Declared.cell(in.Declared.InterruptKey)
	row.EmptyCCExits = in.Declared.cell(in.Declared.EmptyCCExits)
	row.BusPublishScope = in.Declared.cell(in.Declared.BusPublishScope)
	if len(in.Duties) > 0 {
		row.Duties = make(map[string]Cell, len(in.Duties))
		for _, d := range in.Duties {
			name := dutyCellPrefix + d
			if c, ok := in.ObservedDuties[name]; ok {
				row.Duties[name] = c
				continue
			}
			row.Duties[name] = unmeasured()
		}
	}
	return row
}

func unmeasured() Cell { return Cell{Source: SourceUnmeasured} }

// cell is the declared cell for a value the build declared, observed when the
// build declared it and never expiring, or an unmeasured cell when the build
// declared nothing or gave no time to declare it at.
func (d Declared) cell(value string) Cell {
	if value == "" || d.At.IsZero() {
		return unmeasured()
	}
	return Cell{Value: value, ObservedAt: d.At, Source: SourceDeclared}
}
