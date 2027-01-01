package daemon

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"github.com/arcavenae/marvel/internal/api"
)

// The before and after records of a move (design section 5.1), written beside
// the policy's logs. Each is written once and never edited.

type moveReading struct {
	Account    string   `json:"account"`
	Window     string   `json:"window,omitempty"`
	Percent    *float64 `json:"percent,omitempty"`
	ResetsAt   string   `json:"resets_at,omitempty"`
	ObservedAt string   `json:"observed_at,omitempty"`
	Session    string   `json:"session,omitempty"`
}

type moveSeat struct {
	Role    string `json:"role"`
	Name    string `json:"name"`
	Account string `json:"account,omitempty"`
	Home    string `json:"home,omitempty"`
}

type moveRecord struct {
	Move    api.FailoverMove `json:"move"`
	Reading *moveReading     `json:"reading,omitempty"`
	Seats   []moveSeat       `json:"seats"`
}

// recordPath is "" when there is no place for records.
func (r *failoverRunner) recordPath(m *api.FailoverMove, kind string) string {
	if r.dir == "" {
		return ""
	}
	name := m.StartedAt.UTC().Format("20060102T150405.000000000Z") + "-" + kind + ".json"
	return filepath.Join(r.dir, m.Workspace, m.Policy, name)
}

// seats are the live seats of the move's roles, each with the account its own
// recorded home names.
func (r *failoverRunner) seats(m *api.FailoverMove) []moveSeat {
	accounts := r.store.ListAccounts()
	out := []moveSeat{}
	for _, role := range m.Roles {
		for _, s := range r.store.ListSessionsByTeamRole(m.Workspace, m.Team, role) {
			if !s.State.CountsAsAlive() {
				continue
			}
			seat := moveSeat{Role: role, Name: s.Name, Home: s.HomePath}
			for _, a := range accounts {
				if home := a.Env["CLAUDE_CONFIG_DIR"]; home != "" && s.HomePath != "" && filepath.Clean(home) == filepath.Clean(s.HomePath) {
					seat.Account = a.Name
				}
			}
			out = append(out, seat)
		}
	}
	return out
}

// writeRecord writes a record of the kind, once. With no place for records it
// writes nothing.
func (r *failoverRunner) writeRecord(m *api.FailoverMove, kind string, reading *moveReading) error {
	path := r.recordPath(m, kind)
	if path == "" {
		return errors.New("the daemon has no record directory")
	}
	data, err := json.MarshalIndent(moveRecord{Move: *m, Reading: reading, Seats: r.seats(m)}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	return errors.Join(err, f.Close())
}

// after writes the after record of a move that has ended, with the reading the
// before record holds.
func (r *failoverRunner) after(m *api.FailoverMove) {
	var before moveRecord
	if path := r.recordPath(m, "before"); path != "" {
		if data, err := os.ReadFile(path); err == nil {
			if err := json.Unmarshal(data, &before); err != nil {
				log.Printf("failover: %s: %v", path, err)
			}
		}
	}
	if err := r.writeRecord(m, "after", before.Reading); err != nil {
		log.Printf("failover: %s/%s: after record: %v", m.Workspace, m.Policy, err)
	}
}

// recordNote names the before record for an event, only when it is there.
func (r *failoverRunner) recordNote(m *api.FailoverMove) string {
	path := r.recordPath(m, "before")
	if path == "" {
		return ""
	}
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return "; record " + path
}
