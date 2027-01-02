package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// get schedules shows the last run's block (docs/design/blocked-state.md
// section 6, ruling 1): the row carries the run record's fields, and once a
// run without them is the last, the row carries none, so it reads not
// measurable and not the older run's block.
func TestAScheduleRowCarriesTheLastRunsBlock(t *testing.T) {
	d := newHandlerDaemon(t)
	if err := d.store.CreateWorkspace(&api.Workspace{Name: "ws"}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.CreateTeam(&api.Team{Name: "timers", Workspace: "ws", Roles: []api.Role{{
		Name: "refresh", Replicas: 1, Schedule: &api.SchedulePolicy{Cron: "17 6 * * *", Timezone: "Etc/UTC"},
	}}}); err != nil {
		t.Fatal(err)
	}
	// addRun appends a run read from JSON, as a stored record is, and returns
	// the role's row.
	addRun := func(field string) string {
		t.Helper()
		var run api.RunRecord
		if err := json.Unmarshal([]byte(`{"session":"ws/s","outcome":"succeeded","ended_at":"`+rowsNow.Format(time.RFC3339)+`"`+field+`}`), &run); err != nil {
			t.Fatal(err)
		}
		if _, err := d.store.UpdateScheduleStatus("ws/timers/refresh", func(st *api.ScheduleStatus) bool {
			st.History = append(st.History, run)
			return true
		}); err != nil {
			t.Fatal(err)
		}
		rows := d.scheduleRows(rowsNow)
		if len(rows) != 1 {
			t.Fatalf("rows = %+v, want one", rows)
		}
		b, err := json.Marshal(rows[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	measured := `,"blocked":{"cause":{"kind":"refusal","source":"stream","reason":"denied","since":"2026-12-01T11:00:00Z"},"refusals":[]}`
	if row := addRun(measured); !strings.Contains(row, `"reason":"denied"`) {
		t.Fatalf("row = %s, want the last run's block", row)
	}
	if row := addRun(""); strings.Contains(row, `"blocked"`) {
		t.Fatalf("row = %s, want no blocked field after a run without one", row)
	}
}
