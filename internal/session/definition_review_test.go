package session

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/tmux"
)

// wardrobe's library names no source commit, and pairs a role with an identity
// in the entry id. The line follows wardrobe's slice.sh.
func TestSpawnLineIsWardrobesForm(t *testing.T) {
	mgr, _, _ := launchFixture(t)
	pass := &passedCheck{
		company: company.Library{Ident: company.Ident{Name: "wardrobe", Version: "2026-11-01-ecc28ac"}},
		result: &company.Result{
			Company:    &company.Company{Version: "2026-11-01-ecc28ac"},
			Definition: company.Definition{ID: "role/envoy--front-office", Version: "8.1.0", Identity: "front-office@0.1.1", Status: "ratified"},
		},
	}
	line := mgr.spawnLine(builderSession(), pass)
	for _, want := range []string{" role/envoy@8.1.0 ", " identity=front-office@0.1.1 ", " tree=ecc28ac "} {
		if !strings.Contains(line, want) {
			t.Errorf("line %q does not hold %q", line, want)
		}
	}
	// A version outside the dated form names no tree.
	pass.company.Version = "1.4.0"
	if line := mgr.spawnLine(builderSession(), pass); !strings.Contains(line, " tree=none ") {
		t.Errorf("line %q does not hold %q", line, " tree=none ")
	}
}

// definitionSeat is a running seat of the definition role, and the answer to whether
// a successor could start.
func definitionSeat(t *testing.T) (*Manager, *api.Session, func() error) {
	t.Helper()
	mgr, _, _ := launchFixture(t)
	_, _, s := launchedLine(t, mgr)
	return mgr, s, func() error {
		deadline := time.Now().Add(5 * time.Second)
		for {
			err := mgr.SuccessorRefusal(s)
			if err == nil || !strings.Contains(err.Error(), checking) || time.Now().After(deadline) {
				return err
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// A seat started before its role gained the definition may run another
// runtime; the successor takes the role's.
func TestSuccessorIsJudgedByTheRolesRuntime(t *testing.T) {
	_, s, ask := definitionSeat(t)
	s.Runtime = api.Runtime{Name: "codex", Command: "codex"}
	if err := ask(); err != nil {
		t.Errorf("a successor on the role's runtime is refused: %v", err)
	}
}

func TestSuccessorPlacedInAContainerIsRefused(t *testing.T) {
	mgr, _, ask := definitionSeat(t)
	if err := mgr.store.UpdateWorkspace("acme", func(w *api.Workspace) error { w.Placement = api.PlacementContainer; return nil }); err != nil {
		t.Fatal(err)
	}
	editBuilder(t, mgr, func(r *api.Role) { r.ContainerImage = "example/seat" })
	if err := ask(); err == nil {
		t.Error("a successor Create would refuse is called possible")
	}
}

type statusDown struct{ TmuxDriver }

func (statusDown) PaneStatus(string) (tmux.PaneStatus, error) {
	return tmux.PaneStatus{}, errors.New("tmux did not answer")
}

func TestAPaneThatCannotBeReadCountsAsAlive(t *testing.T) {
	mgr, _, ask := definitionSeat(t)
	mgr.driver = statusDown{mgr.driver}
	mgr.Libraries.(*libHost).accepted = nil
	if err := ask(); err == nil {
		t.Error("an unreadable pane was taken for an ended program")
	}
}

func TestLaunchFoldersOfTwoSeatsDoNotCollide(t *testing.T) {
	mgr, _, _ := launchFixture(t)
	if a, b := mgr.launchDir("a/b-c"), mgr.launchDir("a-b/c"); a == b {
		t.Errorf("both seats write in %s", a)
	}
}

func TestAnEmptyDefinitionIsRefused(t *testing.T) {
	mgr, _, _ := launchFixture(t)
	pass := &passedCheck{result: &company.Result{Company: &company.Company{}}}
	s := builderSession()
	s.Runtime = api.Runtime{Name: "claude", Command: "claude"}
	if _, err := mgr.planDefinition(s, pass, false); err == nil {
		t.Error("an empty prompt was planned")
	}
}
