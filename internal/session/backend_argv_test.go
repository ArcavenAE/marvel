package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/tmux"
)

// launchStandIn starts one interactive seat whose harness is a stand-in that
// writes its arguments down, and returns them. err is what Create answered.
func launchStandIn(t *testing.T, ws, harness, backend string, feed string, own ...string) (m *Manager, sess *api.Session, args []string, err error) {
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

	rt := api.Runtime{Name: harness, Command: stand, Args: own, Backend: backend, ContextFeed: feed}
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

// A claude or forestage role with a non-default backend starts with that
// backend in the one --settings file its harness keeps.
func TestBackendRoleStartsWithItsSettings(t *testing.T) {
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
				t.Fatalf("create: %v", err)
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

// An adapter with no settings surface cannot be given the backend, so the
// seat is not started.
func TestBackendRoleWithNoSettingsSurfaceIsRefused(t *testing.T) {
	_, _, args, err := launchStandIn(t, "test-backend-generic", "otherharness", "bedrock", "")
	if err == nil || !strings.Contains(err.Error(), "backend") {
		t.Fatalf("create = %v with args %q, want a refusal that names the backend", err, args)
	}
}

// claude keeps one --settings, so a role that passes its own beside a backend
// is refused.
func TestBackendRoleWithItsOwnSettingsIsRefused(t *testing.T) {
	for i, own := range [][]string{{"--settings", "/nonexistent.json"}, {"--settings=/nonexistent.json"}} {
		ws := fmt.Sprintf("test-backend-own-%d", i)
		_, _, args, err := launchStandIn(t, ws, "claude", "bedrock", "", own...)
		if err == nil || !strings.Contains(err.Error(), "--settings") {
			t.Errorf("create = %v with args %q, want a refusal that names --settings", err, args)
		}
	}
}

// A re-projection writes the file again, backend included.
func TestReprojectKeepsTheBackend(t *testing.T) {
	m, _, args, err := launchStandIn(t, "test-backend-reproject", "claude", "bedrock", api.ContextFeedStatusline)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	files := settingsPassed(args)
	if len(files) != 1 {
		t.Fatalf("--settings passed %d times, want once: %q", len(files), args)
	}
	if werr := os.WriteFile(files[0], []byte("{}"), 0o600); werr != nil {
		t.Fatalf("empty the file: %v", werr)
	}
	m.Reproject()
	raw, rerr := os.ReadFile(files[0])
	if rerr != nil {
		t.Fatalf("read: %v", rerr)
	}
	if !strings.Contains(string(raw), `"CLAUDE_CODE_USE_BEDROCK": "1"`) && !strings.Contains(string(raw), `"CLAUDE_CODE_USE_BEDROCK":"1"`) {
		t.Errorf("the re-projected file lost the backend: %s", raw)
	}
}

// A seat recorded with a file it was never passed is not ok.
func TestVerifyReportsAFileThatWasNotPassed(t *testing.T) {
	m := &Manager{BackendOverlayDir: t.TempDir(), ProjectionDir: t.TempDir()}
	sess := newBackendTestSession("bedrock", nil)
	if _, err := m.applyBackendOverlay(sess, &launchPlan{env: map[string]string{}}); err != nil {
		t.Fatalf("overlay: %v", err)
	}
	sess.BackendIntended, sess.BackendResolved = api.BackendBedrock, api.BackendBedrock
	if v := m.VerifyBackend(*sess); v.OK {
		t.Errorf("verify = ok for a file no harness was passed: %+v", v)
	}
}

// A default backend changes nothing in the arguments. Holds before and after.
func TestDefaultBackendArgumentsAreUnchanged(t *testing.T) {
	for i, backend := range []string{"", "default"} {
		ws := fmt.Sprintf("test-backend-default-%d", i)
		_, _, args, err := launchStandIn(t, ws, "claude", backend, "")
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		want := []string{
			"--session-id", "", "--append-system-prompt",
			"You are squad-worker-g1-0 (role: worker, team: squad, workspace: " + ws + ").",
			"--setting-sources", "user,project,local",
		}
		if len(args) == len(want) {
			want[1] = args[1]
		}
		if !slices.Equal(args, want) {
			t.Errorf("backend %q: args = %q, want %q", backend, args, want)
		}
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
