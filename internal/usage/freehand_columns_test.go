package usage

import (
	"path/filepath"
	"testing"

	"github.com/arcavenae/marvel/internal/runtime/codex"
	rtevents "github.com/arcavenae/marvel/internal/runtime/events"
)

// The token columns add up: fresh, cache read and cache write are the prompt.
// freehand counts cache writes inside its input, as it does cache reads.
func TestFreehandTokenColumnsAddUp(t *testing.T) {
	t.Parallel()
	home := privateDir(t)
	dir := filepath.Join(home, "sessions", "s1")
	freehandMeta(t, dir, nil)
	a, _ := freehandRun(t, home, dir, "")
	sp, _ := a.SessionSpend(testCoords.AgentID)
	if sp.FreshIn != 1235 {
		t.Errorf("fresh input = %d, want 1235: 3400 less 2100 read and 65 written", sp.FreshIn)
	}
	if sum := sp.FreshIn + sp.CacheReadIn + sp.CacheCreationIn; sum != sp.PromptTokens {
		t.Errorf("fresh, cache read and cache write sum to %d, prompt is %d", sum, sp.PromptTokens)
	}
}

// Codex reports no cache write, so its fresh input is input less cached input.
func TestCodexFreshInputIsUnchanged(t *testing.T) {
	t.Parallel()
	a, _, _ := newTestAccountant(t, Table{})
	a.Bind(testCoords, Bind{Harness: codex.Harness})
	a.Observe(testCoords, turnEvent(codex.Harness, rtevents.RequestUsage{
		Layout: rtevents.LayoutSubsumptive, In: 3000, CacheReadIn: 1000, Out: 5,
	}))
	if sp, _ := a.SessionSpend(testCoords.AgentID); sp.FreshIn != 2000 || sp.PromptTokens != 3000 {
		t.Errorf("codex fresh %d of prompt %d, want 2000 of 3000", sp.FreshIn, sp.PromptTokens)
	}
}

// The one exception: a higher session-end total has no cache split, so the
// columns stay as last read and sum to less than the prompt.
func TestFreehandColumnsAfterACorrectedTotal(t *testing.T) {
	t.Parallel()
	a, _, _ := newTestAccountant(t, Table{})
	freehandSteps(t, a, func(string) []streamStep {
		return []streamStep{{line: freehandHigherResult}}
	})
	sp, _ := a.SessionSpend(testCoords.AgentID)
	if sp.FreshIn != 1235 || sp.CacheReadIn != 2100 || sp.CacheCreationIn != 65 || sp.PromptTokens != 5000 {
		t.Errorf("fresh %d, read %d, write %d, prompt %d; want 1235, 2100, 65 and 5000",
			sp.FreshIn, sp.CacheReadIn, sp.CacheCreationIn, sp.PromptTokens)
	}
}
