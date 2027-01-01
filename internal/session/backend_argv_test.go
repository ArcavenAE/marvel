package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/tmux"
)

// launchStandIn starts one interactive seat whose harness is a stand-in that
// writes its arguments down, and returns them. err is what Create answered.
func launchStandIn(t *testing.T, ws, harness, backend string, feed string) (m *Manager, sess *api.Session, args []string, err error) {
	t.Helper()
	skipIfNoTmux(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "argv")
	stand := filepath.Join(dir, harness)
	body := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q.tmp && mv %q.tmp %q\nexec sleep 30\n", out, out, out)
	if werr := os.WriteFile(stand, []byte(body), 0o700); werr != nil {
		t.Fatalf("write stand-in: %v", werr)
	}

	store := api.NewStore()
	driver, derr := tmux.NewDriver()
	if derr != nil {
		t.Fatalf("new driver: %v", derr)
	}
	m = NewManager(store, driver)
	m.BackendOverlayDir = filepath.Join(dir, "backend")
	m.ProjectionDir = filepath.Join(dir, "projection")
	t.Cleanup(func() { _ = m.CleanupWorkspace(ws) })

	rt := api.Runtime{Name: harness, Command: stand, Backend: backend, ContextFeed: feed}
	if cerr := store.CreateWorkspace(&api.Workspace{Name: ws}); cerr != nil {
		t.Fatalf("create workspace: %v", cerr)
	}
	if cerr := store.CreateTeam(&api.Team{
		Name: "squad", Workspace: ws,
		Roles: []api.Role{{Name: "worker", Replicas: 1, Runtime: rt}},
	}); cerr != nil {
		t.Fatalf("create team: %v", cerr)
	}
	sess = &api.Session{Name: "squad-worker-g1-0", Workspace: ws, Team: "squad", Role: "worker", Runtime: rt}
	if err = m.Create(sess); err != nil {
		return m, sess, nil, err
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if b, rerr := os.ReadFile(out); rerr == nil {
			return m, sess, strings.Split(strings.TrimRight(string(b), "\n"), "\n"), nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("the stand-in %s never wrote its arguments", harness)
	return nil, nil, nil, nil
}

// settingsPassed returns the files the arguments name with --settings.
func settingsPassed(args []string) []string {
	var files []string
	for i, a := range args {
		if a == "--settings" && i+1 < len(args) {
			files = append(files, args[i+1])
		} else if v, ok := strings.CutPrefix(a, "--settings="); ok {
			files = append(files, v)
		}
	}
	return files
}

// A role with a non-default backend either starts with that backend in the one
// --settings file its harness keeps, or is not started.
func TestBackendRoleStartsWithItsSettingsOrIsRefused(t *testing.T) {
	tests := []struct {
		name    string
		ws      string
		harness string
		feed    string
	}{
		{"claude", "test-backend-claude", "claude", ""},
		{"claude with a statusline feed", "test-backend-claude-feed", "claude", api.ContextFeedStatusline},
		{"forestage", "test-backend-forestage", "forestage", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, sess, args, err := launchStandIn(t, tc.ws, tc.harness, "bedrock", tc.feed)
			if err != nil {
				if !strings.Contains(err.Error(), "backend") {
					t.Fatalf("create failed for another reason: %v", err)
				}
				return
			}
			files := settingsPassed(args)
			if len(files) != 1 {
				t.Errorf("--settings passed %d times, want once: %q", len(files), args)
				if v := m.VerifyBackend(*sess); v.OK {
					t.Errorf("verify says ok for a seat that was not passed the file: %+v", v)
				}
				return
			}
			raw, rerr := os.ReadFile(files[0])
			if rerr != nil {
				t.Fatalf("read the settings passed: %v", rerr)
			}
			var got struct {
				Env        map[string]string `json:"env"`
				StatusLine map[string]any    `json:"statusLine"`
			}
			if jerr := json.Unmarshal(raw, &got); jerr != nil {
				t.Fatalf("settings passed are not JSON: %v", jerr)
			}
			if got.Env["CLAUDE_CODE_USE_BEDROCK"] != "1" {
				t.Errorf("the settings passed do not select bedrock: %s", raw)
			}
			if tc.feed == api.ContextFeedStatusline && got.StatusLine == nil {
				t.Errorf("the settings passed lost the statusline feed: %s", raw)
			}
		})
	}
}

// The rig sees a --settings when marvel passes one. Holds before and after.
func TestStandInSeesTheStatuslineSettings(t *testing.T) {
	_, _, args, err := launchStandIn(t, "test-backend-control", "claude", "", api.ContextFeedStatusline)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if files := settingsPassed(args); len(files) != 1 {
		t.Errorf("--settings passed %d times, want once: %q", len(files), args)
	}
}
