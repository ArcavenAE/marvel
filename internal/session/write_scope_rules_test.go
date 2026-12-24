package session

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
)

// block is the write block of one started scoped seat.
func startedBlock(t *testing.T) (*sandboxRig, *api.Session) {
	t.Helper()
	r, sess := scopeLaunch(t, false)
	if _, why := started(r, sess); why != "" {
		t.Fatal(why)
	}
	return r, sess
}

func TestStayRuleNamesTheHome(t *testing.T) {
	t.Parallel()
	_, sess := startedBlock(t)
	home, err := api.RealPath(sess.HarnessHome)
	if err != nil {
		t.Fatal(err)
	}
	_, stay, ok := strings.Cut(sess.WriteBlock, "(deny file-write-unlink (require-any")
	if !ok || !strings.Contains(strings.SplitN(stay, "\n(deny", 2)[0], `(literal "`+home+`")`) {
		t.Errorf("the home is not in the third rule:\n%s", sess.WriteBlock)
	}
}

// The seat's home is checked again when the profile is rendered.
func TestHomeCheckedAtRender(t *testing.T) {
	t.Parallel()
	r, sess := scopeLaunch(t, false)
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	sess.HarnessHome = link
	if _, why := started(r, sess); !strings.Contains(why, "is not the folder that was prepared") {
		t.Errorf("held for %q", why)
	}
}

// Protected names follow the volume's own case folding.
func TestProtectedNamesFollowVolumeFolding(t *testing.T) {
	t.Parallel()
	r, sess := startedBlock(t)
	work, err := api.RealPath(r.work)
	if err != nil {
		t.Fatal(err)
	}
	var patterns []*regexp.Regexp
	for _, m := range regexp.MustCompile(`\(regex #"([^"]*)"\)`).FindAllStringSubmatch(sess.WriteBlock, -1) {
		patterns = append(patterns, regexp.MustCompile(m[1]))
	}
	for _, name := range []string{".aws", ".AWS", ".aw\u017f", ".agent\u017f", ".AGENT\u017f"} {
		p := work + "/" + name
		hit := false
		for _, re := range patterns {
			hit = hit || re.MatchString(p)
		}
		if !hit {
			t.Errorf("no rule matches %q", p)
		}
	}
}

// Each per-session handoff folder has one live owner.
func TestHandoffFolderHasOneLiveOwner(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		theirs string // the other role's folder, under the shared root
		state  api.SessionState
		held   bool
	}{
		"same folder":    {"a", api.SessionRunning, true},
		"another folder": {"b", api.SessionRunning, false},
		"ended":          {"a", api.SessionFailed, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, sess := scopeLaunch(t, false)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			policy := func(sub string) *api.ShiftPolicy {
				return &api.ShiftPolicy{Handoff: root + "/" + sub + "/{session}/handoff.md", HandoffMarker: "X"}
			}
			if err := r.store.UpdateTeam("w/squad", func(tm *api.Team) error {
				tm.Roles[0].Shift = policy("a")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.store.CreateTeam(&api.Team{Workspace: "other", Name: "squad", Roles: []api.Role{{Name: "seat", Shift: policy(c.theirs)}}}); err != nil {
				t.Fatal(err)
			}
			otherSeat(t, r, c.state)
			_, why := started(r, sess)
			if got := strings.Contains(why, "another live session has the same handoff folder"); got != c.held || (!c.held && why != "") {
				t.Errorf("held for %q, want held %v", why, c.held)
			}
		})
	}
}

// A role held by write_paths alone keeps one standing refusal across retries.
func TestScopedRefusalStandsAcrossRetries(t *testing.T) {
	spawn := newSandboxSpawnRig(t)
	r := spawn.sandboxRig
	if err := r.store.UpdateTeam("w/squad", func(tm *api.Team) error {
		tm.Roles[0].SandboxProfile = ""
		tm.Roles[0].WritePaths = &[]string{"."}
		tm.Roles[0].WriteScope = &api.WriteScope{WorkDir: r.work, Entries: []api.ScopeEntry{{Path: r.work, Folder: true}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.mgr.SandboxExec = filepath.Join(r.copies, "absent")
	sess := r.session()
	for range 2 {
		s := *sess
		s.CreatedAt = time.Now().UTC()
		if err := r.mgr.Create(&s); !errors.Is(err, ErrPlacementRefused) {
			t.Fatalf("Create = %v, want a placement refusal", err)
		}
	}
	if got := r.refusedEvents(); len(got) != 1 {
		t.Errorf("%d refused events after two attempts, want 1", len(got))
	}
	if got := r.mgr.PlacementRefusals(); len(got) != 1 {
		t.Errorf("%d standing refusals, want 1", len(got))
	}
}
