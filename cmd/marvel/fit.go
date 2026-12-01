package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/arcavenae/marvel/internal/api"
)

// The width fit for `get sessions` (docs/design/get-sessions-output.md
// section 4.2). Diagnostic only: nothing gates on what it hides.
//
// A fit drops columns by a fixed priority and never reflows. What it keeps
// prints in the default column order, not in priority order. The tiers are
// data: a name that is not a registered column yet (LAST-ACTIVE, TOUT, RATE,
// AGE, ACTIVE%) is skipped, so each of those joins by one entry here when its
// ticket lands.

// fitPriority is every default column, most important first. Columns are
// dropped from the tail.
var fitPriority = []string{
	"name", "state", "health", "context", "last-active",
	"llm", "tout", "rate",
	"team", "role", "workdir", "age", "active",
	// Today's other columns close the wide tier, so a wide terminal shows
	// what it always did plus the new columns, and a narrow one drops these
	// first. They stay selectable by name and in the wide set at any width.
	"runtime", "cpu", "rss", "desk", "generation", "workspace",
}

// fitTiers say how much of fitPriority a width class starts from: the
// number of leading entries allowed at or above minWidth. Section 4.2's table
// names the tiers; the six trailing entries are the architect's ruling on
// where today's columns sit (aae-orc-fmgxd).
var fitTiers = []struct{ minWidth, upTo int }{
	{200, 19},
	{120, 8},
	{0, 5},
}

// workdirMaxWidth is the cell width a long WORKDIR is cut to.
const workdirMaxWidth = 32

// fitOptions carry what the fit needs from the command. width 0 means stdout
// is not a terminal, and nothing is fitted.
type fitOptions struct {
	width    int  // terminal width in columns, 0 off a terminal
	explicit bool // the operator named the columns (--columns or the config)
	noTrunc  bool // --no-trunc: print RUNTIME and WORKDIR in full
	// lead columns print first and are never cut by the fit: the KEY column
	// of a view that reads several clusters.
	lead []sessionColumn
	// sticky, in a watch, holds the default columns already drawn: one stays drawn
	// when its cells go blank, and the fit adds each column it draws. Nil outside
	// a watch.
	sticky map[string]bool
}

type fitResult struct {
	cols   []sessionColumn // the columns the table prints
	table  string
	hidden int    // default columns the width left out
	warn   string // an explicit list that does not fit, or empty
}

// terminalWidth is the width of stdout when it is a terminal, else 0. A seam
// so tests set it.
var terminalWidth = func() int {
	fd := int(os.Stdout.Fd())
	if !term.IsTerminal(fd) {
		return 0
	}
	w, _, err := term.GetSize(fd)
	if err != nil || w <= 0 {
		return 0
	}
	return w
}

// columnTrim cuts a cell for the width. Only these two columns are cut, and
// never AGENT NAME: the pane verbs take the printed name (#337).
var columnTrim = map[string]func(string) string{
	"runtime": runtimeBasename,
	"workdir": workdirTrim,
}

// workdirTrim shortens the home prefix to ~ and then cuts, so the cut works on
// the shorter form. The home is the client's own ($HOME), which is the home of
// the daemon's host only when the daemon is local; a path that is not under it
// is left as it is (aae-orc-qe9nn).
func workdirTrim(s string) string {
	return middleEllipsis(tildeHome(s, os.Getenv("HOME")))
}

// tildeHome replaces a leading home directory with ~ when home is a whole path
// element of s. An unset or root home replaces nothing, and a sibling that
// shares the prefix (/home/user2 against /home/user) is not under it.
func tildeHome(s, home string) string {
	home = strings.TrimRight(home, "/")
	if home == "" {
		return s
	}
	switch {
	case s == home:
		return "~"
	case strings.HasPrefix(s, home+"/"):
		return "~" + s[len(home):]
	}
	return s
}

// runtimeBasename is the last path element of a runtime command, marked with
// an ellipsis where the path was cut. A name with no path is already short.
func runtimeBasename(s string) string {
	i := strings.LastIndex(s, "/")
	if i < 0 || i == len(s)-1 {
		return s
	}
	return "…/" + s[i+1:]
}

// middleEllipsis cuts a long directory in the middle, keeping a head and the
// tail, where the directory that tells two seats apart is.
func middleEllipsis(s string) string {
	r := []rune(s)
	if len(r) <= workdirMaxWidth {
		return s
	}
	head := workdirMaxWidth / 4
	tail := workdirMaxWidth - head - 1
	return string(r[:head]) + "…" + string(r[len(r)-tail:])
}

// tierColumns is the default set for a width: the leading part of
// fitPriority the width class allows, as registered columns.
func tierColumns(width int) []sessionColumn {
	upTo := fitTiers[len(fitTiers)-1].upTo
	for _, t := range fitTiers {
		if width >= t.minWidth {
			upTo = t.upTo
			break
		}
	}
	return namedColumns(fitPriority[:upTo])
}

// namedColumns looks names up in the registry and skips any that is not
// registered yet.
func namedColumns(names []string) []sessionColumn {
	var out []sessionColumn
	for _, n := range names {
		if c, ok := lookupSessionColumn(n); ok {
			out = append(out, c)
		}
	}
	return out
}

// displayWidth is the width of one printed line: its rune count. It is the one
// width function the table fit, the totals wrap and the watch height budget
// share (marvel#1598). Wide characters and ambiguous-width ones are not
// counted wider; that is a recorded follow-up.
func displayWidth(s string) int { return utf8.RuneCountInString(s) }

// linePhysicalRows is the rows a terminal width columns wide spends on one printed
// line: max(1, ceil(width/columns)). A line exactly columns wide takes one,
// because terminals defer the wrap. With no width every line is one row.
func linePhysicalRows(line string, columns int) int {
	if columns <= 0 {
		return 1
	}
	return max(1, (displayWidth(line)+columns-1)/columns)
}

// textPhysicalRows is linePhysicalRows summed over the lines of text.
func textPhysicalRows(text string, columns int) int {
	if text == "" {
		return 0
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		n += linePhysicalRows(line, columns)
	}
	return n
}

// tableWidth is the widest printed line of a rendered table.
func tableWidth(table string) int {
	w := 0
	for _, line := range strings.Split(strings.TrimRight(table, "\n"), "\n") {
		w = max(w, displayWidth(line))
	}
	return w
}

// fitSessionTable renders the table for the options. With no width it is
// renderSessionTableCols unchanged. The default is fitted to the width by
// dropping columns from the tail of the priority list. A list the operator
// named is fitted the same way once its `rest` columns are gone: columns are
// hidden by the default fit's order, and a list cut to its last column that is
// still too wide prints whole with a warning (marvel#1598, I-799 R1a C, interim).
func fitSessionTable(sessions []api.Session, cols []sessionColumn, o fitOptions) fitResult {
	if o.width <= 0 {
		// Not a terminal: byte for byte what get sessions printed before the
		// fit, nothing cut, whatever the columns hold.
		cols = append(append([]sessionColumn(nil), o.lead...), cols...)
		return fitResult{table: renderSessionTableCols(sessions, cols), cols: cols}
	}
	if o.explicit {
		cols = append(append([]sessionColumn(nil), o.lead...), cols...)
		cols, cut := fitRestColumns(sessions, cols, o)
		cols, hid := hideNamedColumns(sessions, cols, o)
		table := renderTrimmed(sessions, cols, o)
		var warn string
		if w := tableWidth(table); w > o.width {
			warn = fmt.Sprintf("note: the selected columns are %d wide, wider than the terminal (%d); printing them all", w, o.width)
		}
		return fitResult{table: table, warn: warn, cols: cols, hidden: cut + hid}
	}

	cands, blank := tierColumns(o.width), map[string]bool(nil)
	if hideBlankColumns {
		cands, blank = dropBlankColumns(sessions, cands, o.sticky)
	}
	fitted := append(append([]sessionColumn(nil), o.lead...), cands...)
	table := renderTrimmed(sessions, fitted, o)
	for len(fitted) > len(o.lead)+1 && tableWidth(table) > o.width {
		fitted = fitted[:len(fitted)-1]
		table = renderTrimmed(sessions, fitted, o)
	}
	// The priority list decided what stays; the default order decides how it
	// prints. The lead columns stay first.
	fitted = append(slices.Clone(fitted[:len(o.lead)]), inPrintOrder(fitted[len(o.lead):])...)
	table = renderTrimmed(sessions, fitted, o)
	shown := make(map[string]bool, len(fitted))
	for _, c := range fitted {
		shown[c.name] = true
		if o.sticky != nil {
			o.sticky[c.name] = true
		}
	}
	hidden := 0
	for _, c := range namedColumns(fitPriority) {
		if !shown[c.name] && !blank[c.name] {
			hidden++
		}
	}
	return fitResult{table: table, hidden: hidden, cols: fitted}
}

// hideBlankColumns is whether the default table leaves out a column that is
// blank on every row. A variable so a test of what a column carries can keep a
// bare fixture's blank columns; production never changes it.
var hideBlankColumns = true

// keepWhenBlank are the columns the default table draws even when every cell is
// blank: the ones that say which seat a row is and what it is doing.
var keepWhenBlank = map[string]bool{"workspace": true, "name": true, "state": true}

// dropBlankColumns leaves out of the default set each column whose cell is "-" or
// empty on every row, so the table does not spend its width on dashes. It keeps
// every column when there are no rows, and the columns in keepWhenBlank. The
// names it dropped are returned, so the hidden-columns note does not count them
// as cut by the width. A named column list never comes here.
func dropBlankColumns(sessions []api.Session, cols []sessionColumn, sticky map[string]bool) ([]sessionColumn, map[string]bool) {
	if len(sessions) == 0 {
		return cols, nil
	}
	homes := countServiceHomes(sessions)
	rows := make([]sessionRow, len(sessions))
	for i, s := range sessions {
		rows[i] = newSessionRow(s, homes)
	}
	var kept []sessionColumn
	dropped := map[string]bool{}
	for _, c := range cols {
		blank := !keepWhenBlank[c.name] && !sticky[c.name]
		for _, r := range rows {
			if cell := strings.TrimSpace(c.pick(r)); cell != "" && cell != "-" {
				blank = false
				break
			}
		}
		if blank {
			dropped[c.name] = true
			continue
		}
		kept = append(kept, c)
	}
	return kept, dropped
}

// restCutSequence is the order the columns a `rest` token added are cut in:
// first the ones outside fitPriority, in reverse registry order, then the
// others in reverse fitPriority order.
func restCutSequence(cols []sessionColumn) []string {
	inRest := make(map[string]bool, len(cols))
	for _, c := range cols {
		if c.fromRest {
			inRest[c.name] = true
		}
	}
	var order []string
	for i := len(sessionColumnRegistry) - 1; i >= 0; i-- {
		if n := sessionColumnRegistry[i].name; inRest[n] && !slices.Contains(fitPriority, n) {
			order = append(order, n)
		}
	}
	for i := len(fitPriority) - 1; i >= 0; i-- {
		if n := fitPriority[i]; inRest[n] {
			order = append(order, n)
		}
	}
	return order
}

// fitRestColumns cuts the columns a `rest` token added until the table fits
// the width, and returns the list in its printed order with the number cut.
// Columns the operator named, and lead columns, are never cut, so a list that
// is too wide with every `rest` column gone is returned as it is, for the
// caller to note. Like the default fit, it stops at one column after the lead
// ones, so a list of `rest` alone never prints a blank table. A list with no
// `rest` comes back unchanged.
func fitRestColumns(sessions []api.Session, cols []sessionColumn, o fitOptions) ([]sessionColumn, int) {
	order := restCutSequence(cols)
	cut := 0
	for cut < len(order) && len(cols) > len(o.lead)+1 && tableWidth(renderTrimmed(sessions, cols, o)) > o.width {
		name := order[cut]
		cols = slices.DeleteFunc(slices.Clone(cols), func(c sessionColumn) bool { return c.fromRest && c.name == name })
		cut++
	}
	return cols, cut
}

// namedHideSequence is the order the columns of a named list are hidden in,
// after the `rest` columns: the list's columns inside fitPriority from its
// tail, AGENT NAME excepted; then the list's columns outside fitPriority, in
// reverse registry order; AGENT NAME last. Lead columns are never in it.
func namedHideSequence(cols []sessionColumn, lead int) []string {
	have := make(map[string]bool, len(cols))
	for _, c := range cols[lead:] {
		have[c.name] = true
	}
	var order []string
	for i := len(fitPriority) - 1; i >= 0; i-- {
		if n := fitPriority[i]; n != "name" && have[n] {
			order = append(order, n)
		}
	}
	for i := len(sessionColumnRegistry) - 1; i >= 0; i-- {
		if n := sessionColumnRegistry[i].name; have[n] && n != "name" && !slices.Contains(fitPriority, n) {
			order = append(order, n)
		}
	}
	if have["name"] {
		order = append(order, "name")
	}
	return order
}

// hideNamedColumns hides columns of a named list, in namedHideSequence order,
// until the table fits the width, and returns the list in its printed order
// with the number hidden. Like the default fit it stops at one column after
// the lead ones; a table still too wide then is the caller's to note.
func hideNamedColumns(sessions []api.Session, cols []sessionColumn, o fitOptions) ([]sessionColumn, int) {
	hidden := 0
	for _, name := range namedHideSequence(cols, len(o.lead)) {
		if len(cols) <= len(o.lead)+1 || tableWidth(renderTrimmed(sessions, cols, o)) <= o.width {
			break
		}
		cols = slices.DeleteFunc(slices.Clone(cols), func(c sessionColumn) bool { return c.name == name })
		hidden++
	}
	return cols, hidden
}

// renderTrimmed renders cols, cutting RUNTIME and WORKDIR unless --no-trunc.
func renderTrimmed(sessions []api.Session, cols []sessionColumn, o fitOptions) string {
	if o.noTrunc {
		return renderSessionTableCols(sessions, cols)
	}
	out := make([]sessionColumn, len(cols))
	for i, c := range cols {
		if trim, ok := columnTrim[c.name]; ok {
			pick := c.pick
			c.pick = func(r sessionRow) string { return trim(pick(r)) }
		}
		out[i] = c
	}
	return renderSessionTableCols(sessions, out)
}
