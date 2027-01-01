package team

import (
	"slices"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// reapply applies the fixture's team again with the given shift block on its
// role, "" for none.
func (f *stepFixture) reapply(shift string) {
	f.t.Helper()
	m, err := api.ParseManifestBytes([]byte("workspace:\n  name: " + f.ws() + "\nteams:\n- name: squad\n  roles:\n  - name: " + f.role +
		"\n    replicas: 2\n    runtime: {image: claude, command: claude}\n" + shift))
	if err != nil {
		f.t.Fatalf("parse: %v", err)
	}
	if err := m.Apply(f.store); err != nil {
		f.t.Fatalf("apply: %v", err)
	}
}

// An apply may take the role's handoff away while its seats are asked. The
// daemon survives, the seats are missing and nothing shifts.
func TestAnApplyThatRemovesTheHandoffDuringTheStep(t *testing.T) {
	t.Parallel()
	for name, shift := range map[string]string{
		"no shift block": "",
		"no handoff":     "    shift: {on: max-age, max_age: 240h}\n",
	} {
		f := newStepFixture(t, "test-step-apply")
		f.ask()
		f.reapply(shift)
		f.write(0)
		f.write(1)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: the tick panicked: %v", name, r)
				}
			}()
			f.tick()
			got := f.tick()
			if got.Shift.Phase != api.ShiftNone || len(got.Replacements) != 0 {
				t.Errorf("%s: shift %q, replacements %v, want neither", name, got.Shift.Phase, got.Replacements)
			}
		}()
		if st := f.ctrl.RoleHandoffsOf(f.teamKey, f.role); !slices.Equal(st.Missing, f.seats) || len(st.Written) != 0 {
			t.Errorf("%s: handoffs = %+v, want both missing", name, st)
		}
		f.refusesShift(name)
		if err := f.ctrl.DropRoleHandoffs(f.teamKey, f.role); err != nil || len(f.team().ShiftRequests) != 0 {
			t.Errorf("%s: drop: %v, requests %+v", name, err, f.team().ShiftRequests)
		}
	}
}
