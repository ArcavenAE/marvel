package api

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

const tomlWithUnknownKeys = `
[workspace]
name = "ws"
[[team]]
name = "crew"
library = "x"
[[team.role]]
name = "worker"
replicas = 1
frobnicate = true
[team.role.runtime]
command = "/bin/sleep"
wibble = 1
`

const yamlWithUnknownKeys = `
workspace:
  name: ws
teams:
  - name: crew
    library: x
    roles:
      - name: worker
        replicas: 1
        frobnicate: true
        runtime:
          command: /bin/sleep
          wibble: 1
`

func TestAManifestNamesEveryTeamAndRoleKeyItDoesNotKnow(t *testing.T) {
	for format, src := range map[string]string{"toml": tomlWithUnknownKeys, "yaml": yamlWithUnknownKeys} {
		t.Run(format, func(t *testing.T) {
			m, err := ParseManifestBytes([]byte(src))
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(m.UnknownKeys(), "\n")
			for _, key := range []string{"library", "frobnicate", "wibble"} {
				if !strings.Contains(got, key) {
					t.Errorf("unknown keys = %q, want %s named", got, key)
				}
			}
			for _, key := range []string{"replicas", "command", "name"} {
				if strings.Contains(got, key) {
					t.Errorf("unknown keys = %q, names the known key %s", got, key)
				}
			}
		})
	}
}

// storedTeam is a team record as a newer release would write it: one role with
// a key this release does not know, one without, and a team key of its own.
func storedTeam(t *testing.T) []byte {
	t.Helper()
	b, err := json.Marshal(Team{Name: "crew", Workspace: "ws", Generation: 1, Roles: []Role{
		{Name: "new", Replicas: 1, Runtime: Runtime{Command: "/bin/sleep"}},
		{Name: "plain", Replicas: 1, Runtime: Runtime{Command: "/bin/sleep"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte(`"Name":"new"`), []byte(`"Name":"new","Library":{"name":"x","b":1,"a":2}`), 1)
	return bytes.Replace(b, []byte(`{"Name":"crew"`), []byte(`{"Name":"crew","TeamLibrary":"y"`), 1)
}

func openStored(t *testing.T, record []byte) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	seedRawRows(t, path, map[string]map[string]any{string(bucketTeams): {"ws/crew": json.RawMessage(record)}})
	s := NewStore()
	if err := s.OpenBolt(path); err != nil {
		t.Fatal(err)
	}
	return s, path
}

// rewrite changes the team, so it is persisted again, and returns the record.
func rewrite(t *testing.T, s *Store, path string) []byte {
	t.Helper()
	if err := s.UpdateTeam("ws/crew", func(tm *Team) error { tm.Generation++; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseBolt(); err != nil {
		t.Fatal(err)
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{ReadOnly: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var out []byte
	if err := db.View(func(tx *bolt.Tx) error {
		out = bytes.Clone(tx.Bucket(bucketTeams).Get([]byte("ws/crew")))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func rawRole(t *testing.T, record []byte, i int) string {
	t.Helper()
	var tm struct{ Roles []json.RawMessage }
	if err := json.Unmarshal(record, &tm); err != nil || len(tm.Roles) <= i {
		t.Fatalf("record %s: %v", record, err)
	}
	return string(tm.Roles[i])
}

func TestAStoredRoleWithAnUnknownKeyIsHeldAndTheOthersLoad(t *testing.T) {
	s, _ := openStored(t, storedTeam(t))
	t.Cleanup(func() { _ = s.CloseBolt() })
	tm, err := s.GetTeam("ws/crew")
	if err != nil || len(tm.Roles) != 2 {
		t.Fatalf("team = %+v, %v", tm, err)
	}
	if tm.Roles[0].Held == "" || strings.Join(tm.Roles[0].UnknownKeys, ",") != "Library" {
		t.Errorf("new role held = %q, unknown = %v, want held for Library", tm.Roles[0].Held, tm.Roles[0].UnknownKeys)
	}
	if tm.Roles[1].Held != "" || len(tm.Roles[1].UnknownKeys) != 0 {
		t.Errorf("plain role held = %q, unknown = %v, want it loaded as before", tm.Roles[1].Held, tm.Roles[1].UnknownKeys)
	}
}

func TestAHeldRoleKeepsItsStoredBytes(t *testing.T) {
	before := storedTeam(t)
	s, path := openStored(t, before)
	after := rewrite(t, s, path)
	if got, want := rawRole(t, after, 0), rawRole(t, before, 0); got != want {
		t.Errorf("stored role = %s\nwant          %s", got, want)
	}
}

func TestAStoredTeamKeepsATeamKeyItDoesNotKnow(t *testing.T) {
	s, path := openStored(t, storedTeam(t))
	after := rewrite(t, s, path)
	if !bytes.Contains(after, []byte(`"TeamLibrary":"y"`)) {
		t.Errorf("record = %s, lost the team key", after)
	}
}
