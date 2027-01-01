package register

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/arcavenae/marvel/internal/asof"
)

// dutyCellPrefix starts the name of every duty cell. It is the prefix
// api.DutyCellName adds, which a test holds equal, so the register does not
// import the store for four characters.
const dutyCellPrefix = "duty."

// DeclaredWord is what a declared cell renders as in place of its value.
const DeclaredWord = "declared"

// Cell is one reading of the register: a string value with its age and source.
type Cell = asof.Cell[string]

// Row is one seat's row. The cell fields are the first-build set of the
// design (section 5) without the scope and ask cells.
type Row struct {
	// Seat is the session key the row describes.
	Seat string `json:"seat"`

	Role    Cell `json:"role"`
	Team    Cell `json:"team"`
	Harness Cell `json:"harness"`
	Host    Cell `json:"host"`

	Alive     Cell `json:"alive"`
	PaneAlive Cell `json:"pane.alive"`

	HarnessVersion Cell `json:"harness.version"`
	HarnessCovered Cell `json:"harness.covered"`
	HarnessReader  Cell `json:"harness.reader"`

	InterruptKey    Cell `json:"interrupt.key"`
	EmptyCCExits    Cell `json:"empty_c_c_exits"`
	BusPublishScope Cell `json:"bus.publish_scope"`

	// The mail cells (R17): the watcher's reading of the seat's oldest unread
	// mail, never mail.depth as health.
	MailOldestAge Cell `json:"mail.oldest_age"`
	MailLastAckAt Cell `json:"mail.last_ack_at"`
	MailSource    Cell `json:"mail.source"`

	// LoginState is where the login of the seat's account stands.
	LoginState Cell `json:"login.state"`

	// Duties holds one cell for each duty the seat's role declares, keyed by
	// the full cell name, "duty." plus the duty name, the key ReadinessCells
	// uses. A bare duty name is never a key.
	Duties map[string]Cell `json:"duties,omitempty"`
}

// named is a cell with its name, in render order.
type named struct {
	name string
	cell Cell
}

// cells lists the row's cells in render order: the fixed cells, then the duty
// cells by name.
func (r Row) cells() []named {
	out := []named{
		{"role", r.Role},
		{"team", r.Team},
		{"harness", r.Harness},
		{"host", r.Host},
		{"alive", r.Alive},
		{"pane.alive", r.PaneAlive},
		{"harness.version", r.HarnessVersion},
		{"harness.covered", r.HarnessCovered},
		{"harness.reader", r.HarnessReader},
		{"interrupt.key", r.InterruptKey},
		{"empty_c_c_exits", r.EmptyCCExits},
		{"bus.publish_scope", r.BusPublishScope},
		{"mail.oldest_age", r.MailOldestAge},
		{"mail.last_ack_at", r.MailLastAckAt},
		{"mail.source", r.MailSource},
		{"login.state", r.LoginState},
	}
	duties := make([]string, 0, len(r.Duties))
	for d := range r.Duties {
		duties = append(duties, d)
	}
	sort.Strings(duties)
	for _, d := range duties {
		out = append(out, named{d, r.Duties[d]})
	}
	return out
}

// CellNames lists the name of every cell of the row, in render order: the
// fixed cells, then the duty cells by name.
func (r Row) CellNames() []string {
	cells := r.cells()
	names := make([]string, len(cells))
	for i, c := range cells {
		names[i] = c.name
	}
	return names
}

// Render prints the row at now: the seat, then one line for each cell. A value
// prints only while fresh, "?" once expired, and "-" when never observed, with
// the source after it when the cell names why. A declared cell prints the word
// "declared" and not its value, and does not expire into "?".
func (r Row) Render(now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-18s %s\n", "seat", r.Seat)
	for _, c := range r.cells() {
		fmt.Fprintf(&b, "%-18s %s\n", c.name, renderCell(c.cell, now))
	}
	return b.String()
}

// RenderCell prints one cell as Render does: a value while fresh, "?" once
// expired, "-" and the reason code when there is no reading.
func RenderCell(c Cell, now time.Time) string { return renderCell(c, now) }

// noReading is a cell that holds a reason code and no value. It reads "-" even
// when it has an observed time (a watcher that is not running names the last
// pass it completed).
func noReading(c Cell) bool {
	return c.Value == "" && c.Source != "" && c.Source != SourceDeclared && ValidReason(c.Source)
}

func renderCell(c Cell, now time.Time) string {
	if c.Source == SourceDeclared && c.State(now) != asof.None {
		return DeclaredWord
	}
	if noReading(c) && c.State(now) != asof.None {
		return asof.DashNone + " " + c.Source
	}
	text := c.Render(now, func(v string) string { return v })
	if text == asof.DashNone && c.Source != "" {
		return text + " " + c.Source
	}
	return text
}
