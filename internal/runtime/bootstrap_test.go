package runtime

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// Every registered adapter says whether marvel prepares its harness elsewhere,
// and none of them refuses, changes the launch context or writes into the
// directory. A new adapter has to be added to the table.
func TestBootstrapOfEveryRegisteredAdapter(t *testing.T) {
	t.Parallel()
	want := map[string]Outcome{
		"claude": OutcomeElsewhere, "forestage": OutcomeElsewhere,
		"codex": OutcomeElsewhere, "opencode": OutcomeElsewhere,
		"goose": OutcomeElsewhere, "freehand": OutcomeElsewhere,
		"generic": OutcomeNone, "simulator": OutcomeNone,
	}
	reg := NewRegistry()
	if len(reg.adapters) != len(want) {
		t.Errorf("registered adapters = %d, table has %d", len(reg.adapters), len(want))
	}
	for name, a := range reg.adapters {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			newCtx := func() *LaunchContext {
				return &LaunchContext{
					Session: &api.Session{Name: "s", Workspace: "w", WorkDir: dir},
					Role:    &api.Role{Name: "r", Permissions: "plan"},
					Cluster: "c",
				}
			}
			ctx := newCtx()
			res, refused := Bootstrap(a, ctx, dir)
			if res.Outcome != want[name] {
				t.Errorf("outcome = %q, want %q", res.Outcome, want[name])
			}
			if refused != nil {
				t.Errorf("refusal = %v, want none", refused)
			}
			if !reflect.DeepEqual(ctx, newCtx()) {
				t.Errorf("the launch context changed: %+v", ctx)
			}
			if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
				t.Errorf("directory after bootstrap = %v, %v, want it empty", left, err)
			}
		})
	}
}

type fakeBootstrapper struct {
	Adapter
	res BootstrapResult
	err error
}

func (f fakeBootstrapper) Bootstrap(*LaunchContext, string) (BootstrapResult, error) {
	return f.res, f.err
}

func TestBootstrapSettlesWhatAnAdapterReports(t *testing.T) {
	t.Parallel()
	refusal := &BootstrapRefusal{Step: "trust", Reason: "cannot be set"}
	broke := errors.New("config is locked")
	cases := []struct {
		name    string
		res     BootstrapResult
		err     error
		want    Outcome
		refused bool
		lost    string
	}{
		{"a refusal", BootstrapResult{}, refusal, OutcomeRefused, true, ""},
		{"a wrapped refusal beside a done result", BootstrapResult{Outcome: OutcomeDone}, fmt.Errorf("seed: %w", refusal), OutcomeRefused, true, ""},
		{"a refused outcome with no error", BootstrapResult{Outcome: OutcomeRefused}, nil, OutcomeRefused, true, ""},
		{"a refused outcome beside a plain error", BootstrapResult{Outcome: OutcomeRefused}, broke, OutcomeRefused, true, ""},
		{"an error beside a done result", BootstrapResult{Outcome: OutcomeDone}, broke, OutcomeDegraded, false, "config is locked"},
		{"an error beside a none result", BootstrapResult{Outcome: OutcomeNone}, broke, OutcomeDegraded, false, "config is locked"},
		{"an error alone", BootstrapResult{}, broke, OutcomeDegraded, false, "config is locked"},
		{"no outcome at all", BootstrapResult{}, nil, OutcomeDegraded, false, "no outcome"},
		{"done", BootstrapResult{Outcome: OutcomeDone}, nil, OutcomeDone, false, ""},
		{"degraded stays degraded", BootstrapResult{Outcome: OutcomeDegraded, Lost: []string{"hooks"}}, nil, OutcomeDegraded, false, "hooks"},
		{"none stays none", BootstrapResult{Outcome: OutcomeNone}, nil, OutcomeNone, false, ""},
		{"elsewhere stays elsewhere", BootstrapResult{Outcome: OutcomeElsewhere}, nil, OutcomeElsewhere, false, ""},
		{"an outcome nobody defined", BootstrapResult{Outcome: "fine"}, nil, OutcomeDegraded, false, "fine"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, refused := Bootstrap(fakeBootstrapper{Adapter: &Generic{}, res: tc.res, err: tc.err}, &LaunchContext{}, "/d")
			if res.Outcome != tc.want {
				t.Errorf("outcome = %q, want %q", res.Outcome, tc.want)
			}
			if (refused != nil) != tc.refused {
				t.Errorf("refusal = %v, want refused=%v", refused, tc.refused)
			}
			// The adapter's own refusal is handed on; one marvel makes for it
			// still says which step refused and why.
			if refused != nil && errors.Is(tc.err, refusal) && refused != refusal {
				t.Errorf("refusal = %+v, want the adapter's %+v", refused, refusal)
			}
			if refused != nil && (refused.Step == "" || refused.Reason == "") {
				t.Errorf("refusal = %+v, want a step and a reason", refused)
			}
			// Marvel's own refusal carries what the adapter said went wrong.
			if refused != nil && tc.err == broke && !strings.Contains(refused.Reason, broke.Error()) {
				t.Errorf("refusal reason = %q, want it to mention %q", refused.Reason, broke)
			}
			if tc.lost != "" && !strings.Contains(strings.Join(res.Lost, "; "), tc.lost) {
				t.Errorf("lost = %q, want it to mention %q", res.Lost, tc.lost)
			}
		})
	}
}

// The adapter's steps and losses reach the caller, beside an error too.
func TestBootstrapKeepsTheAdaptersAccount(t *testing.T) {
	t.Parallel()
	steps := []Step{{Name: "trust", Lever: "file", Target: "/d", Outcome: OutcomeDegraded, Reason: "locked", Wrote: true}}
	for _, tc := range []struct {
		outcome Outcome
		err     error
	}{
		{OutcomeDone, nil},
		{OutcomeDone, errors.New("config is locked")},
		{OutcomeDegraded, nil},
		{OutcomeDegraded, &BootstrapRefusal{Step: "trust", Reason: "cannot be set"}},
		{OutcomeRefused, nil},
	} {
		err := tc.err
		res, _ := Bootstrap(fakeBootstrapper{Adapter: &Generic{}, res: BootstrapResult{Outcome: tc.outcome, Steps: steps, Lost: []string{"hooks"}}, err: err}, &LaunchContext{}, "/d")
		if !reflect.DeepEqual(res.Steps, steps) {
			t.Errorf("with error %v: steps = %+v, want %+v", err, res.Steps, steps)
		}
		if len(res.Lost) == 0 || res.Lost[0] != "hooks" {
			t.Errorf("with error %v: lost = %q, want the adapter's first", err, res.Lost)
		}
	}
}

// An adapter with no Bootstrapper prepares nothing.
func TestBootstrapOfAnAdapterWithoutOne(t *testing.T) {
	t.Parallel()
	type bare struct{ Adapter }
	res, refused := Bootstrap(bare{&Generic{}}, &LaunchContext{}, "/d")
	if res.Outcome != OutcomeNone || refused != nil {
		t.Errorf("outcome = %q, refusal = %v, want none and no refusal", res.Outcome, refused)
	}
}
