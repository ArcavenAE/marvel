package api

import (
	"bytes"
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

// The walk must name an entry as the decoder names it, or a hold on it ends.
func TestAKeyIsReportedUnderTheNameTheDecoderReads(t *testing.T) {
	for _, name := range []string{"007", "1e3", "0x1f", "2026-01-02"} {
		t.Run(name, func(t *testing.T) {
			m, err := ParseManifestBytes([]byte("workspace: {name: ws}\nteams:\n  - name: " + name + "\n    spice: x\n    roles:\n      - name: " + name + "\n        library: x\n        replicas: 0\n        runtime: {command: /bin/sleep}\n"))
			if err != nil {
				t.Fatal(err)
			}
			want := []string{name + "/" + name + ": library", name + ": spice"}
			if got := m.UnknownKeys(); !slices.Equal(got, want) {
				t.Errorf("unknown = %v, want %v", got, want)
			}
		})
	}
}

func applyYAMLRole(t *testing.T, s *Store, entry string) (*Manifest, Role) {
	t.Helper()
	m, err := ParseManifestBytes([]byte("workspace: {name: ws}\nteams:\n  - name: crew\n    roles:\n" + entry))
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

func TestAHoldIsKeptForARoleNamedByANumber(t *testing.T) {
	s, _ := openStored(t, bytes.Replace(storedTeam(t), []byte(`"Name":"new"`), []byte(`"Name":"007"`), 1))
	t.Cleanup(func() { _ = s.CloseBolt() })
	m, role := applyYAMLRole(t, s, "      - name: 007\n        library: x\n        replicas: 0\n        runtime: {command: /bin/sleep}\n")
	if role.Held == "" {
		t.Errorf("the hold ended with an unknown key still in the entry (removed = %v)", m.RemovedKeys())
	}
}

// YAML decodes a mapping with a key that is not text into another map type.
func TestAKeyThatIsNotTextIsUnknownAndHidesNoOther(t *testing.T) {
	for _, tc := range []struct {
		name, doc string
		want      []string
	}{
		{"role", "  - name: crew\n    roles:\n      - name: new\n        7: x\n        library: x\n        replicas: 0\n        runtime: {command: /bin/sleep}\n", []string{"crew/new: 7", "crew/new: library"}},
		{"team", "  - name: crew\n    7: x\n    spice: x\n    roles:\n      - name: new\n        replicas: 0\n        runtime: {command: /bin/sleep}\n", []string{"crew: 7", "crew: spice"}},
		{"nested", "  - name: crew\n    roles:\n      - name: new\n        replicas: 0\n        runtime: {command: /bin/sleep, true: x}\n", []string{"crew/new: runtime.true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := ParseManifestBytes([]byte("workspace: {name: ws}\nteams:\n" + tc.doc))
			if err != nil {
				t.Fatal(err)
			}
			if got := m.UnknownKeys(); !slices.Equal(got, tc.want) {
				t.Errorf("unknown = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAHoldIsKeptWhenTheEntryHasAKeyThatIsNotText(t *testing.T) {
	m, role := applyYAMLRole(t, heldStore(t), "      - name: new\n        7: x\n        replicas: 0\n        runtime: {command: /bin/sleep}\n")
	if role.Held == "" {
		t.Errorf("the hold ended with an unknown key still in the entry (removed = %v)", m.RemovedKeys())
	}
}

// An unknown key's value can be one the schema-less decode refuses.
func TestAFileTheWalkCannotReadIsRefused(t *testing.T) {
	_, err := ParseManifestBytes([]byte("workspace: {name: ws}\nteams:\n  - name: crew\n    roles:\n      - name: new\n        library: {[a]: 1}\n        replicas: 0\n        runtime: {command: /bin/sleep}\n"))
	if err == nil {
		t.Error("parse passed a file whose unknown keys could not be read")
	}
}

// TOML matches a key in any case, so two of them would name an entry either way.
func TestAnEntryWithTwoNameKeysIsRefused(t *testing.T) {
	for _, tc := range []struct{ label, team, role string }{
		{"team", "name = \"crew\"\nNAME = \"other\"\n", "name = \"new\"\n"},
		{"role", "name = \"crew\"\n", "name = \"new\"\nNAME = \"other\"\n"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			_, err := ParseManifestBytes([]byte("[workspace]\nname = \"ws\"\n[[team]]\n" + tc.team + "[[team.role]]\n" + tc.role + "replicas = 0\n[team.role.runtime]\ncommand = \"/bin/sleep\"\n"))
			if err == nil || !strings.Contains(err.Error(), "more than one name key") {
				t.Errorf("error = %v, want a refusal of the second name key", err)
			}
		})
	}
}

// The decoder skips a null list entry, so names must be matched past it.
func TestANullEntryDoesNotShiftTheNames(t *testing.T) {
	m, err := ParseManifestBytes([]byte("workspace: {name: ws}\nteams:\n  - ~\n  - name: crew\n    roles:\n      - ~\n      - name: new\n        library: x\n        replicas: 0\n        runtime: {command: /bin/sleep}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.UnknownKeys(); !slices.Equal(got, []string{"crew/new: library"}) {
		t.Errorf("unknown = %v, want [crew/new: library]", got)
	}
}

// Another tool may store the unknown keys of a role in another order.
func TestARoleIsNotKeptWholeForTheOrderOfItsKeys(t *testing.T) {
	var old Role
	if err := json.Unmarshal([]byte(`{"Name":"new","Library":1,"Spice":2}`), &old); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(old.UnknownKeys)
	m := &Manifest{unknown: []string{"crew/new: library"}}
	out := m.keepHolds(&Team{Workspace: "ws", Name: "crew"}, []Role{old}, []Role{{Name: "new", Replicas: 3}})
	if out[0].Replicas != 3 || len(m.KeptRoles()) != 0 {
		t.Errorf("replicas = %d, kept = %v, want the file applied", out[0].Replicas, m.KeptRoles())
	}
}
