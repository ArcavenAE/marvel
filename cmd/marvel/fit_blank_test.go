package main

// The default table on a terminal leaves out a column that is blank on every row
// (operator ask I-936: "way too busy"). The columns are opt-out of nothing: a
// named column list, a pipe and a table with no rows keep every column.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// keepBlankColumns lets a test whose fixture is bare see every default column.
func keepBlankColumns(t *testing.T) {
	t.Helper()
	old := hideBlankColumns
	hideBlankColumns = false
	t.Cleanup(func() { hideBlankColumns = old })
}

func blankFixture() []api.Session {
	var rows []api.Session
	for i := 0; i < 3; i++ {
		s := sampled(fmt.Sprintf("seat-%d", i), api.SessionRunning, 12, 300<<20)
		rows = append(rows, s)
	}
	return rows
}

func defaultHeaderLine(t *testing.T, sessions []api.Session, width int) (header, note string) {
	t.Helper()
	withRateClock(t)
	cols, explicit, err := loadSessionColumnsSel("")
	if err != nil {
		t.Fatal(err)
	}
	_, table, post := renderSessionsParts(sessions, cols, "", fitOptions{width: width, explicit: explicit})
	return strings.SplitN(table, "\n", 2)[0], post
}

// A column whose cell is "-" or empty on every row is not drawn, and the hidden
// note does not count it as cut by the width.
func TestTheDefaultTableLeavesOutAColumnThatIsBlankOnEveryRow(t *testing.T) {
	header, note := defaultHeaderLine(t, blankFixture(), 200)
	// LLM, LAST-ACTIVE and CTX% are all "-" for this fixture.
	for _, gone := range []string{"LLM", "LAST-ACTIVE", "CTX%"} {
		if strings.Contains(header, gone) {
			t.Errorf("%s is blank on every row and should not be drawn:\n%s", gone, header)
		}
	}
	for _, kept := range []string{"WORKSPACE", "AGENT NAME", "STATE", "HEALTH", "mCPU", "RSS"} {
		if !strings.Contains(header, kept) {
			t.Errorf("%s has values (or names the seat) and must stay:\n%s", kept, header)
		}
	}
	if strings.Contains(note, "columns hidden at this width") && !strings.Contains(note, "blank") {
		t.Errorf("a blank column is not one the width cut:\n%s", note)
	}
}

// One row with a value brings the column back.
func TestAColumnWithOneValueStays(t *testing.T) {
	rows := blankFixture()
	rows[1].ContextModel = "model-x"
	header, _ := defaultHeaderLine(t, rows, 200)
	if !strings.Contains(header, "LLM") {
		t.Errorf("LLM has a value on one row and must be drawn:\n%s", header)
	}
}

// A table with no rows keeps every column, and a named list is never thinned.
func TestAnEmptyTableAndANamedListKeepTheirColumns(t *testing.T) {
	header, _ := defaultHeaderLine(t, nil, 200)
	if !strings.Contains(header, "LLM") {
		t.Errorf("an empty table keeps its columns:\n%s", header)
	}
	withRateClock(t)
	cols, explicit, err := loadSessionColumnsSel("name,llm")
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := renderSessionsParts(blankFixture(), cols, "", fitOptions{width: 200, explicit: explicit})
	if !strings.Contains(strings.SplitN(table, "\n", 2)[0], "LLM") {
		t.Errorf("a column the operator named stays even when blank:\n%s", table)
	}
}

// In a watch, a column that has been drawn stays drawn for the life of that
// watch: a column with a value on one frame and blank on the next is still
// there, so the layout does not shift between redraws.
func TestAColumnTheWatchHasShownStaysShown(t *testing.T) {
	withRateClock(t)
	setWidth(t, 200)
	cols, explicit, err := loadSessionColumnsSel("")
	if err != nil {
		t.Fatal(err)
	}
	headerOf := func(ws *watchSort, sessions []api.Session) string {
		ws.explicit = explicit
		ws.lastSessions = sessions
		frame := ws.sessionsViewTotals(sessions, "", fitOptions{width: 200, explicit: explicit, sticky: ws.stickyColumns()}, "", nil)
		return strings.SplitN(frame, "\n", 2)[0]
	}
	withValue := blankFixture() // mCPU and RSS have values
	blank := []api.Session{plain("seat-0"), plain("seat-1")}

	ws := newWatchState(cols)
	if h := headerOf(ws, withValue); !strings.Contains(h, "mCPU") {
		t.Fatalf("fixture: mCPU should be drawn while it has values:\n%s", h)
	}
	if h := headerOf(ws, blank); !strings.Contains(h, "mCPU") || !strings.Contains(h, "RSS") {
		t.Errorf("a column the watch has shown must stay drawn when its cells go blank:\n%s", h)
	}

	// A watch that never saw a value does not draw the blank column.
	fresh := newWatchState(cols)
	if h := headerOf(fresh, blank); strings.Contains(h, "mCPU") {
		t.Errorf("control: a watch that has not shown mCPU leaves it out while it is blank:\n%s", h)
	}
}
