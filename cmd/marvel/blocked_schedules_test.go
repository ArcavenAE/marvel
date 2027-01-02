package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// The BLOCKED cell of get schedules: the last run's cause, "-" for a measured
// run with none, "n/m" for a run record without the fields, and "-" where no
// run is recorded.
func TestGetSchedulesShowsTheLastRunsBlock(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct{ row, want string }{
		"blocked":    {`{"outcome":"succeeded","blocked":{"cause":{"kind":"refusal","source":"stream","reason":"denied"},"refusals":[]}}`, "refusal:denied"},
		"not":        {`{"outcome":"succeeded","blocked":{"cause":null,"refusals":[]}}`, "-"},
		"old record": {`{"outcome":"succeeded"}`, "n/m"},
		"no run":     {`{}`, "-"},
	} {
		t.Run(name, func(t *testing.T) {
			var row api.ScheduleRow
			if err := json.Unmarshal([]byte(tc.row), &row); err != nil {
				t.Fatal(err)
			}
			at := slices.Index(scheduleHeader, "BLOCKED")
			if at < 0 {
				t.Fatalf("header = %s, want a BLOCKED column", strings.Join(scheduleHeader, " "))
			}
			if got := scheduleCells(row, now)[at]; got != tc.want {
				t.Fatalf("cell = %q, want %q", got, tc.want)
			}
		})
	}
}
