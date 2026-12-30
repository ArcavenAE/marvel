package api

import (
	"bytes"
	"encoding/json"
	"path/filepath"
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
	b = bytes.Replace(b, []byte(`"Name":"defined"`), []byte(`"Name":"defined","Definition":"d"`), 1)
	b = bytes.Replace(b, []byte(`{"Name":"crew"`), []byte(`{"Name":"crew","Company":"c"`), 1)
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
	for _, want := range []string{`"Company":"c"`, `"Definition":"d"`} {
		if !bytes.Contains(after, []byte(want)) {
			t.Errorf("record = %s, lost %s", after, want)
		}
	}
}
