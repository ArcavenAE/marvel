package api

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// The legacy workdir stamp rewrites a team with its own marshal.
func TestTheWorkDirStampKeepsATeamKeyItDoesNotKnow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	writeV1(t, path, v1Fixture{})
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketTeams).Put([]byte("ws/crew"), storedTeam(t))
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := NewStore()
	if err := s.OpenBoltWithOptions(path, BoltOptions{LegacyCwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	after := rewrite(t, s, path)
	if !bytes.Contains(after, []byte(`"WorkDirSource":"`+WorkDirSourceLegacy+`"`)) {
		t.Fatalf("record = %s, the stamp did not run", after)
	}
	for _, want := range []string{`"TeamLibrary":"y"`, `"Library":{`} {
		if !bytes.Contains(after, []byte(want)) {
			t.Errorf("record = %s, lost %s in the stamp", after, want)
		}
	}
}

// encoding/json matches keys without regard to case, so a case variant of a
// known key is known.
func TestAKeyThatDiffersOnlyInCaseIsKnown(t *testing.T) {
	record := bytes.Replace(storedTeam(t), []byte(`"Name":"new","Library"`), []byte(`"name":"new","Library"`), 1)
	s, path := openStored(t, record)
	tm, err := s.GetTeam("ws/crew")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tm.Roles[0].UnknownKeys, ","); got != "Library" {
		t.Errorf("unknown keys = %q, want Library alone", got)
	}
	role := rawRole(t, rewrite(t, s, path), 0)
	if n := strings.Count(strings.ToLower(role), `"name":"new"`); n != 1 {
		t.Errorf("role = %s, the name is stored %d times", role, n)
	}
}

func TestAnUnknownKeyInsideAKnownTeamObjectIsKeptAndNamed(t *testing.T) {
	var fields map[string]any
	if err := json.Unmarshal(storedTeam(t), &fields); err != nil {
		t.Fatal(err)
	}
	budget, ok := fields["Budget"].(map[string]any)
	if !ok {
		t.Fatalf("fixture has no Budget object: %v", fields)
	}
	budget["MaxSpice"] = 3
	record, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	s, path := openStored(t, record)
	tm, err := s.GetTeam("ws/crew")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(tm.UnknownKeys, "Budget.MaxSpice") || !slices.Contains(tm.UnknownKeys, "TeamLibrary") {
		t.Errorf("team unknown keys = %v, want TeamLibrary and Budget.MaxSpice", tm.UnknownKeys)
	}
	if after := rewrite(t, s, path); !bytes.Contains(after, []byte(`"MaxSpice":3`)) {
		t.Errorf("record = %s, lost the nested key", after)
	}
}

// An apply declares the whole team, so it replaces stored unknown keys and says
// which.
func TestAnApplyReplacesUnknownTeamKeysAndNamesThem(t *testing.T) {
	s, path := openStored(t, storedTeam(t))
	m, err := ParseManifestBytes([]byte("[workspace]\nname = \"ws\"\n[[team]]\nname = \"crew\"\n[[team.role]]\nname = \"plain\"\nreplicas = 0\n[team.role.runtime]\ncommand = \"/bin/sleep\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(s); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(m.RemovedKeys(), "ws/crew: TeamLibrary") {
		t.Errorf("removed = %v, want the team key named", m.RemovedKeys())
	}
	if after := rewrite(t, s, path); bytes.Contains(after, []byte("TeamLibrary")) {
		t.Errorf("record = %s, kept a key the file replaced", after)
	}
}

// The positive control: the role that carries an unknown key is held, its
// sibling runs, and both keys survive a write and a reload.
func TestATeamKeyAloneHoldsNoRole(t *testing.T) {
	b, err := json.Marshal(Team{Name: "crew", Workspace: "ws", Generation: 1, Roles: []Role{
		{Name: "defined", Replicas: 1}, {Name: "plain", Replicas: 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte(`"Name":"defined"`), []byte(`"Name":"defined","Launch":"d"`), 1)
	b = bytes.Replace(b, []byte(`{"Name":"crew"`), []byte(`{"Name":"crew","TeamLibrary":"c"`), 1)
	s, path := openStored(t, b)
	rewrite(t, s, path)
	again := NewStore()
	if err := again.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	tm, err := again.GetTeam("ws/crew")
	if err != nil {
		t.Fatal(err)
	}
	if tm.Roles[0].Held == "" || tm.Roles[1].Held != "" {
		t.Errorf("held = %q and %q, want only the role with the key held", tm.Roles[0].Held, tm.Roles[1].Held)
	}
	after := rewrite(t, again, path)
	for _, want := range []string{`"TeamLibrary":"c"`, `"Launch":"d"`} {
		if !bytes.Contains(after, []byte(want)) {
			t.Errorf("record = %s, lost %s", after, want)
		}
	}
}

func TestAnUnknownKeyInsideAStoredRoleObjectHoldsTheRole(t *testing.T) {
	record := bytes.Replace(storedTeam(t), []byte(`"Name":"new","Library":{"name":"x","b":1,"a":2}`), []byte(`"Name":"new"`), 1)
	record = bytes.Replace(record, []byte(`"Runtime":{`), []byte(`"Runtime":{"Launch":"recipe",`), 1)
	s, path := openStored(t, record)
	tm, err := s.GetTeam("ws/crew")
	if err != nil {
		t.Fatal(err)
	}
	if tm.Roles[0].Held == "" || !slices.Equal(tm.Roles[0].UnknownKeys, []string{"Runtime.Launch"}) {
		t.Errorf("held = %q, unknown = %v, want held for Runtime.Launch", tm.Roles[0].Held, tm.Roles[0].UnknownKeys)
	}
	if after := rewrite(t, s, path); !bytes.Contains(after, []byte(`"Launch":"recipe"`)) {
		t.Errorf("record = %s, lost the nested role key", after)
	}
}

// Every start creates a session row, so the store refuses one for a held role.
func TestNoSessionOfARoleWithUnknownKeysIsCreated(t *testing.T) {
	s, _ := openStored(t, storedTeam(t))
	t.Cleanup(func() { _ = s.CloseBolt() })
	err := s.CreateSession(&Session{Name: "n", Workspace: "ws", Team: "crew", Role: "new"})
	if err == nil || !strings.Contains(err.Error(), "Library") {
		t.Errorf("create for the held role = %v, want a refusal naming Library", err)
	}
	if err := s.CreateSession(&Session{Name: "p", Workspace: "ws", Team: "crew", Role: "plain"}); err != nil {
		t.Errorf("create for its sibling: %v", err)
	}
}

// The way back: applying an entry without the key releases the hold.
func TestApplyingARoleWithoutTheKeyReleasesTheHold(t *testing.T) {
	s, path := openStored(t, storedTeam(t))
	if tm, err := s.GetTeam("ws/crew"); err != nil || tm.Roles[0].Held == "" {
		t.Fatalf("role = %+v, %v; want it held before the apply", tm.Roles, err)
	}
	m, err := ParseManifestBytes([]byte("[workspace]\nname = \"ws\"\n[[team]]\nname = \"crew\"\n[[team.role]]\nname = \"new\"\nreplicas = 0\n[team.role.runtime]\ncommand = \"/bin/sleep\"\n"))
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
	if tm.Roles[0].Held != "" || len(tm.Roles[0].UnknownKeys) != 0 {
		t.Errorf("held = %q, unknown = %v, want both cleared", tm.Roles[0].Held, tm.Roles[0].UnknownKeys)
	}
	if after := rewrite(t, s, path); bytes.Contains(after, []byte("Library\":{")) {
		t.Errorf("record = %s, kept the role key", after)
	}
}

// fill sets every exported field of v, so no known key is left unexercised.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Float64:
		v.SetFloat(1)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0))
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(k)
		fill(e)
		v.SetMapIndex(k, e)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if f.IsExported() && f.Tag.Get("json") != "-" {
				fill(v.Field(i))
			}
		}
	}
}

// A role with every known field set reports only the one key that is unknown.
func TestAFullyPopulatedRoleReportsOnlyTheUnknownKey(t *testing.T) {
	var role Role
	fill(reflect.ValueOf(&role).Elem())
	role.Name = "new"
	b, err := json.Marshal(Team{Name: "crew", Workspace: "ws", Roles: []Role{role}})
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte(`"Name":"new"`), []byte(`"Name":"new","Bogus":1`), 1)
	var tm Team
	if err := json.Unmarshal(b, &tm); err != nil {
		t.Fatal(err)
	}
	if got := tm.Roles[0].UnknownKeys; !slices.Equal(got, []string{"Bogus"}) {
		t.Errorf("unknown keys = %v, want Bogus alone", got)
	}
}

// A guard, not a red test: no shipped example has a key this release does not
// know.
func TestShippedExamplesHaveNoUnknownKeys(t *testing.T) {
	files, err := filepath.Glob("../../examples/*")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, f := range files {
		m, err := ParseManifest(f)
		if err != nil {
			continue // not a team file
		}
		seen++
		if got := m.UnknownKeys(); len(got) != 0 {
			t.Errorf("%s: unknown keys = %v", f, got)
		}
	}
	if seen == 0 {
		t.Fatal("no example was checked")
	}
}
