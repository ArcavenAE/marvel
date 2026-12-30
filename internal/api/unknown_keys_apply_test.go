package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func heldStore(t *testing.T) *Store {
	t.Helper()
	s, _ := openStored(t, storedTeam(t))
	t.Cleanup(func() { _ = s.CloseBolt() })
	return s
}

func applyNewRole(t *testing.T, s *Store, extra string) (*Manifest, Role) {
	t.Helper()
	m, err := ParseManifestBytes([]byte("[workspace]\nname = \"ws\"\n[[team]]\nname = \"crew\"\n[[team.role]]\nname = \"new\"\nreplicas = 0\n" + extra + "[team.role.runtime]\ncommand = \"/bin/sleep\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(s); err != nil {
		t.Fatal(err)
	}
	tm, err := s.GetTeam("ws/crew")
	if err != nil {
		t.Fatal(err)
	}
	return m, tm.Roles[0]
}

func TestAHeldRoleStaysHeldWhileTheFileStillHasAnUnknownKey(t *testing.T) {
	_, role := applyNewRole(t, heldStore(t), "library = \"x\"\n")
	if role.Held == "" || !slices.Equal(role.UnknownKeys, []string{"Library"}) {
		t.Errorf("held = %q, unknown = %v, want the hold kept", role.Held, role.UnknownKeys)
	}
	if role.Replicas != 0 {
		t.Errorf("replicas = %d, want the file's known fields applied", role.Replicas)
	}
}

func TestAnApplyNamesTheRoleKeysItDrops(t *testing.T) {
	m, role := applyNewRole(t, heldStore(t), "")
	if role.Held != "" {
		t.Errorf("held = %q, want the hold ended", role.Held)
	}
	if !slices.Contains(m.RemovedKeys(), "ws/crew/new: Library") {
		t.Errorf("removed = %v, want the role key named", m.RemovedKeys())
	}
}

// A role key and a team key, one of each nested, with values no answer may hold.
func secretTeam(t *testing.T) []byte {
	t.Helper()
	r := strings.NewReplacer(
		`"b":1,"a":2`, `"token":"secret-role"`,
		`"TeamLibrary":"y"`, `"TeamLibrary":"secret-team"`,
		`"Runtime":{`, `"Runtime":{"Launch":"secret-nested",`,
	)
	var fields map[string]any
	if err := json.Unmarshal([]byte(r.Replace(string(storedTeam(t)))), &fields); err != nil {
		t.Fatal(err)
	}
	budget, ok := fields["Budget"].(map[string]any)
	if !ok {
		t.Fatalf("fixture has no Budget object: %v", fields)
	}
	budget["MaxSpice"] = "secret-budget"
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRedactSendsUnknownKeyNamesAndNotValues(t *testing.T) {
	s, path := openStored(t, secretTeam(t))
	tm, err := s.GetTeam("ws/crew")
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(Redact([]Team{tm}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secret-") {
		t.Errorf("answer holds an unknown value: %s", b)
	}
	for _, name := range []string{`"Library"`, `"TeamLibrary"`, `"Launch"`, `"MaxSpice"`} {
		if !strings.Contains(string(b), name) {
			t.Errorf("answer lost the name %s", name)
		}
	}
	stored := string(rewrite(t, s, path))
	for _, v := range []string{"secret-role", "secret-team", "secret-nested", "secret-budget"} {
		if !strings.Contains(stored, v) {
			t.Errorf("the store lost %s: %s", v, stored)
		}
	}
}

// TOML matches a key in any case, so the names in a hold must too.
func TestAHoldIsKeptWhateverCaseNameIsWrittenIn(t *testing.T) {
	for _, tc := range []struct{ label, team, role string }{
		{"role", "name", "Name"},
		{"team", "Name", "name"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			s := heldStore(t)
			m, err := ParseManifestBytes([]byte("[workspace]\nname = \"ws\"\n[[team]]\n" + tc.team + " = \"crew\"\n[[team.role]]\n" + tc.role + " = \"new\"\nreplicas = 0\nlibrary = \"x\"\n[team.role.runtime]\ncommand = \"/bin/sleep\"\n"))
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Apply(s); err != nil {
				t.Fatal(err)
			}
			tm, err := s.GetTeam("ws/crew")
			if err != nil {
				t.Fatal(err)
			}
			if tm.Roles[0].Held == "" {
				t.Errorf("the hold ended with an unknown key still in the entry (removed = %v)", m.RemovedKeys())
			}
		})
	}
}

// A kept key inside a block the applied entry leaves out must survive a reload.
func TestAKeptKeyUnderAnOmittedBlockSurvivesAReload(t *testing.T) {
	var old Role
	if err := json.Unmarshal([]byte(`{"Name":"new","Shift":{"Newthing":1}}`), &old); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{unknown: []string{"crew/new: library"}}
	out := m.keepHolds(&Team{Name: "crew"}, []Role{old}, []Role{{Name: "new"}})
	b, err := json.Marshal(out[0])
	if err != nil {
		t.Fatal(err)
	}
	var back Role
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(back.UnknownKeys, []string{"Shift.Newthing"}) {
		t.Errorf("unknown keys after a reload = %v, want [Shift.Newthing] and the hold kept", back.UnknownKeys)
	}
	if back.Held == "" {
		t.Error("held is empty after a reload, want the hold kept")
	}
}

// An apply says which held role it left as stored, and only then.
func TestAnApplyNamesTheRoleItKeptAsStored(t *testing.T) {
	var old Role
	if err := json.Unmarshal([]byte(`{"Name":"new","Shift":{"Newthing":1}}`), &old); err != nil {
		t.Fatal(err)
	}
	team := &Team{Workspace: "ws", Name: "crew"}
	for _, tc := range []struct {
		name  string
		entry Role
		want  []string
	}{
		{"block left out", Role{Name: "new", Replicas: 3}, []string{"ws/crew/new"}},
		{"block kept", Role{Name: "new", Replicas: 3, Shift: &ShiftPolicy{}}, nil},
	} {
		m := &Manifest{unknown: []string{"crew/new: library"}}
		m.keepHolds(team, []Role{old}, []Role{tc.entry})
		if got := m.KeptRoles(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: kept roles = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// YAML reads a bare number as a number, and the decoder still takes it as a name.
func TestANumericNameIsReadAsTheName(t *testing.T) {
	if got := nameOf(map[string]any{"name": 7}); got != "7" {
		t.Errorf("name = %q, want 7", got)
	}
}
