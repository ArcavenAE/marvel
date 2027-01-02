package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// get schedules shows the last run's block (docs/design/blocked-state.md
// section 6, ruling 1), so its row carries the run record's fields, and
// carries none for a record without them.
func TestAScheduleRowCarriesTheLastRunsBlock(t *testing.T) {
	blocked := `"blocked":{"cause":{"kind":"refusal","source":"stream","reason":"denied","since":"2026-12-01T11:00:00Z"},"refusals":[]}`
	for name, tc := range map[string]struct {
		field string
		want  bool
	}{
		"measured":   {"," + blocked, true},
		"old record": {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			var run api.RunRecord
			if err := json.Unmarshal([]byte(`{"session":"ws/s","outcome":"succeeded","ended_at":"`+rowsNow.Format(time.RFC3339)+`"`+tc.field+`}`), &run); err != nil {
				t.Fatal(err)
			}
			d := newHandlerDaemon(t)
			if err := d.store.CreateWorkspace(&api.Workspace{Name: "ws"}); err != nil {
				t.Fatal(err)
			}
			if err := d.store.CreateTeam(&api.Team{Name: "timers", Workspace: "ws", Roles: []api.Role{{
				Name: "refresh", Replicas: 1, Schedule: &api.SchedulePolicy{Cron: "17 6 * * *", Timezone: "Etc/UTC"},
			}}}); err != nil {
				t.Fatal(err)
			}
			if _, err := d.store.UpdateScheduleStatus("ws/timers/refresh", func(st *api.ScheduleStatus) bool {
				st.History = []api.RunRecord{run}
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
			if got := strings.Contains(string(b), `"reason":"denied"`); got != tc.want {
				t.Fatalf("row = %s, want the block carried: %v", b, tc.want)
			}
			if !tc.want {
				control := `"blocked"`
				if strings.Contains(string(b), control) {
					t.Fatalf("row = %s, want no blocked field", b)
				}
			}
		})
	}
}
