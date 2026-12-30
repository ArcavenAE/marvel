package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// marvel#452: a role with several replicas may declare max-age, because a
// max-age marker replaces only the seat it asked (docs/design/per-seat-replace.md,
// D11). These tests drive the daemon from apply to the replacement, with real
// seats, and check after every pass that a seat nobody asked is untouched.

const multiMaxAgeTeam = "crew"

// multiPastAge is how old a seat is made: past the 8h arm and past its deferral,
// so the ask does not wait on the seat being quiet.
const multiPastAge = 100 * time.Hour

// multiMaxAgeManifest is one role, "seat", with the given replica count and a
// 8h max-age arm whose handoff files live in dir.
func multiMaxAgeManifest(ws string, replicas int, dir string, withMaxAge bool) string {
	shift := ""
	if withMaxAge {
		shift = fmt.Sprintf(`        shift:
          on: max-age
          max_age: 8h
          handoff: %s/{session}.md
          handoff_marker: END HANDOFF
`, dir)
	}
	return fmt.Sprintf(`
workspace:
  name: %s
teams:
  - name: %s
    roles:
      - name: seat
        replicas: %d
        runtime:
          command: sleep
          args: ["300"]
%s`, ws, multiMaxAgeTeam, replicas, shift)
}

func multiSeats(d *Daemon, ws string) []api.Session {
	seats := d.store.ListSessionsByTeamRole(ws, multiMaxAgeTeam, "seat")
	sort.Slice(seats, func(i, j int) bool { return seats[i].Name < seats[j].Name })
	return seats
}

// startMultiReplica applies the manifest and returns the daemon with its seats.
func startMultiReplica(t *testing.T, ws string, replicas int) (*Daemon, string, []api.Session) {
	t.Helper()
	d := newHandlerDaemon(t)
	dir := t.TempDir()
	if resp := applyManifest(t, d, multiMaxAgeManifest(ws, replicas, dir, true)); resp.Error != "" {
		t.Fatalf("apply max-age on %d replicas: %s", replicas, resp.Error)
	}
	seats := multiSeats(d, ws)
	if len(seats) != replicas {
		t.Fatalf("seats after apply = %d, want %d", len(seats), replicas)
	}
	return d, dir, seats
}

// ageSeat makes the seat multiPastAge old.
func ageSeat(t *testing.T, d *Daemon, s api.Session) {
	t.Helper()
	if err := d.store.UpdateSession(s.Key(), func(live *api.Session) error {
		live.CreatedAt = time.Now().UTC().Add(-multiPastAge)
		live.State = api.SessionRunning
		return nil
	}); err != nil {
		t.Fatalf("age %s: %v", s.Key(), err)
	}
}

func multiTeam(t *testing.T, d *Daemon, ws string) api.Team {
	t.Helper()
	team, err := d.store.GetTeam(ws + "/" + multiMaxAgeTeam)
	if err != nil {
		t.Fatalf("get team: %v", err)
	}
	return team
}

// tickUntil runs reconcile passes until done reports true or the limit passes,
// and fails with what when it does not.
func tickUntil(t *testing.T, d *Daemon, ws string, limit time.Duration, what string, done func(api.Team) bool) api.Team {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		d.teamCtrl.ReconcileOnce()
		team := multiTeam(t, d, ws)
		if done(team) {
			return team
		}
		if time.Now().After(deadline) {
			t.Fatalf("after %s: %s; requests %+v, replacements %+v", limit, what, team.ShiftRequests, team.Replacements)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// reread returns the seat's current row.
func reread(t *testing.T, d *Daemon, s api.Session) api.Session {
	t.Helper()
	got, err := d.store.GetSession(s.Key())
	if err != nil {
		t.Fatalf("read %s: %v", s.Key(), err)
	}
	return got
}

// gone reports whether the seat's row has been deleted.
func gone(d *Daemon, s api.Session) bool {
	_, err := d.store.GetSession(s.Key())
	return err != nil
}

// successorsOf lists the seats of the role born as the replacement of key.
func successorsOf(d *Daemon, ws, key string) []api.Session {
	var out []api.Session
	for _, s := range multiSeats(d, ws) {
		if s.Predecessor == key {
			out = append(out, s)
		}
	}
	return out
}

func writeMarker(t *testing.T, dir string, s api.Session) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, s.Name+".md"), []byte("notes\nEND HANDOFF\n"), 0o600); err != nil {
		t.Fatalf("write marker for %s: %v", s.Name, err)
	}
}

// assertUnchanged fails unless the seat still has the row it started with.
func assertUnchanged(t *testing.T, d *Daemon, s api.Session) {
	t.Helper()
	got, err := d.store.GetSession(s.Key())
	if err != nil || !got.CreatedAt.Equal(s.CreatedAt) {
		t.Fatalf("sibling %s changed: row %+v, err %v", s.Key(), got, err)
	}
}

// Apply to tick, end to end: two replicas declare max-age, seat A is past the
// age and seat B is under it, A writes its marker, and only A is replaced.
func TestMaxAgeOnTwoReplicasReplacesOnlyTheSeatPastTheAge(t *testing.T) {
	const ws = "maxmulti-one"
	d, dir, seats := startMultiReplica(t, ws, 2)
	a, b := seats[0], seats[1]
	ageSeat(t, d, a)

	team := tickUntil(t, d, ws, 15*time.Second, "seat A was never asked for a handoff", func(tm api.Team) bool {
		_, ok := tm.ShiftRequests[a.Key()]
		return ok
	})
	if _, asked := team.ShiftRequests[b.Key()]; asked {
		t.Fatalf("seat %s is under the age and was asked: %+v", b.Key(), team.ShiftRequests)
	}
	assertUnchanged(t, d, b)

	writeMarker(t, dir, a)
	// The replacement starts, completes and clears within a few passes, so it
	// is seen by its effect on the seats: A is deleted and a successor of A runs.
	team = tickUntil(t, d, ws, 30*time.Second, "seat A was never replaced after its marker", func(api.Team) bool {
		return gone(d, a)
	})
	assertUnchanged(t, d, b)
	if got := successorsOf(d, ws, a.Key()); len(got) != 1 || got[0].Role != "seat" {
		t.Fatalf("successors of %s = %+v, want exactly one seat born as its replacement", a.Key(), got)
	}
	if got := successorsOf(d, ws, b.Key()); len(got) != 0 {
		t.Fatalf("successors of %s = %+v, want none: it was never asked", b.Key(), got)
	}
	if team.Shift.Phase != api.ShiftNone {
		t.Fatalf("shift phase = %q, want none: a replacement is not a shift", team.Shift.Phase)
	}
	tickUntil(t, d, ws, 30*time.Second, "the replacement of A never cleared", func(tm api.Team) bool {
		return len(tm.Replacements) == 0
	})
	assertUnchanged(t, d, b)
	if got := len(multiSeats(d, ws)); got != 2 {
		t.Fatalf("seats after the replacement = %d, want 2", got)
	}
}

// Both seats past the age with both markers written: one replacement stands at
// a time, the other seat's request and marker are held and its row is untouched
// until its own entry starts, and each seat is replaced only on its own marker.
func TestMaxAgeOnTwoReplicasReplacesBothSeatsOneAfterTheOther(t *testing.T) {
	const ws = "maxmulti-both"
	d, dir, seats := startMultiReplica(t, ws, 2)
	a, b := seats[0], seats[1]
	ageSeat(t, d, a)
	ageSeat(t, d, b)
	// The rows as aged are the ones to compare against.
	a, b = reread(t, d, a), reread(t, d, b)

	tickUntil(t, d, ws, 20*time.Second, "both seats were not asked", func(tm api.Team) bool {
		_, okA := tm.ShiftRequests[a.Key()]
		_, okB := tm.ShiftRequests[b.Key()]
		return okA && okB
	})
	writeMarker(t, dir, a)
	writeMarker(t, dir, b)

	byKey := map[string]api.Session{a.Key(): a, b.Key(): b}
	replaced := map[string]bool{}
	deadline := time.Now().Add(90 * time.Second)
	for len(replaced) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("after 90s: replaced %v, requests %+v", replaced, multiTeam(t, d, ws).ShiftRequests)
		}
		before := len(replaced)
		d.teamCtrl.ReconcileOnce()
		team := multiTeam(t, d, ws)
		if len(team.Replacements) > 1 {
			t.Fatalf("replacements = %+v, want at most one standing", team.Replacements)
		}
		for key, s := range byKey {
			if gone(d, s) {
				replaced[key] = true
			}
		}
		if len(replaced)-before > 1 {
			t.Fatalf("both seats were replaced in one pass: %v", replaced)
		}
		for key, s := range byKey {
			if replaced[key] {
				continue
			}
			// Not yet replaced: the row is its own, and its request and marker wait.
			assertUnchanged(t, d, s)
			if _, ok := team.ShiftRequests[key]; !ok {
				t.Fatalf("request of %s dropped while the other seat was replaced: %+v", key, team.ShiftRequests)
			}
			if _, err := os.Stat(filepath.Join(dir, s.Name+".md")); err != nil {
				t.Fatalf("marker of %s gone: %v", key, err)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	for key := range byKey {
		if got := successorsOf(d, ws, key); len(got) != 1 {
			t.Fatalf("successors of %s = %+v, want exactly one", key, got)
		}
	}
	tickUntil(t, d, ws, 30*time.Second, "a replacement is still standing", func(tm api.Team) bool {
		return len(tm.Replacements) == 0
	})
	if got := len(multiSeats(d, ws)); got != 2 {
		t.Fatalf("seats at the end = %d, want 2", got)
	}
}

// Desk mldvam-2: apply warns, naming the role and how many seats are already
// past the age, because the first ticks after it ask each of them. It is a
// warning and never a refusal.
func TestApplyWarnsOfSeatsAlreadyPastTheMaxAge(t *testing.T) {
	for _, replicas := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d replicas", replicas), func(t *testing.T) {
			ws := fmt.Sprintf("maxwarn-%d", replicas)
			d := newHandlerDaemon(t)
			dir := t.TempDir()
			if resp := applyManifest(t, d, multiMaxAgeManifest(ws, replicas, dir, false)); resp.Error != "" {
				t.Fatalf("first apply: %s", resp.Error)
			}
			seats := multiSeats(d, ws)
			if len(seats) != replicas {
				t.Fatalf("seats = %d, want %d", len(seats), replicas)
			}
			for _, s := range seats {
				ageSeat(t, d, s)
			}
			resp := applyManifest(t, d, multiMaxAgeManifest(ws, replicas, dir, true))
			if resp.Error != "" {
				t.Fatalf("apply max-age with seats past the age: %s; want a warning and no refusal", resp.Error)
			}
			want := fmt.Sprintf("%d seat", replicas)
			if replicas > 1 {
				want += "s"
			}
			var found string
			for _, adv := range advisoriesOf(t, resp) {
				if strings.Contains(adv, "role seat") && strings.Contains(adv, want+" ") && strings.Contains(adv, "max-age") {
					found = adv
				}
			}
			if found == "" {
				t.Fatalf("advisories = %q, want one naming role seat and %q past the max-age", advisoriesOf(t, resp), want)
			}
		})
	}
}

// With no seat past the age, apply says nothing about a backlog.
func TestApplyDoesNotWarnWhenNoSeatIsPastTheMaxAge(t *testing.T) {
	const ws = "maxwarn-none"
	d := newHandlerDaemon(t)
	dir := t.TempDir()
	if resp := applyManifest(t, d, multiMaxAgeManifest(ws, 1, dir, false)); resp.Error != "" {
		t.Fatalf("first apply: %s", resp.Error)
	}
	resp := applyManifest(t, d, multiMaxAgeManifest(ws, 1, dir, true))
	if resp.Error != "" {
		t.Fatalf("apply max-age: %s", resp.Error)
	}
	for _, adv := range advisoriesOf(t, resp) {
		if strings.Contains(adv, "past the max-age") {
			t.Fatalf("advisory %q, want none when no seat is past the age", adv)
		}
	}
}
