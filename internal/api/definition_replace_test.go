package api

import (
	"strings"
	"testing"
)

// A health restart and a new run of a definition role start the new seat
// first, so a schedule that replaces would overlap two runs.
func TestAReplacingScheduleOnADefinitionRoleIsRefused(t *testing.T) {
	t.Parallel()
	doc := scheduleManifest("headless", `  definition = "role/builder"`,
		"cron = \"17 6 * * *\"\ntimezone = \"Etc/UTC\"\nconcurrency = \"replace\"")
	if _, err := ParseManifestBytes([]byte(doc)); err == nil || !strings.Contains(err.Error(), "replace") {
		t.Errorf("apply = %v, want a refusal of concurrency = \"replace\"", err)
	}
	stored := Role{
		Name: "r", Definition: "role/builder", Runtime: Runtime{Command: "claude"},
		Schedule: &SchedulePolicy{Cron: "17 6 * * *", Timezone: "Etc/UTC", Concurrency: ScheduleConcurrencyReplace},
	}
	if StoredScheduleRefusal(stored) == "" {
		t.Error("a stored definition role that replaces is not refused")
	}
	stored.Definition = ""
	if why := StoredScheduleRefusal(stored); why != "" {
		t.Errorf("a role with no definition is refused: %s", why)
	}
}
