package runtime

import (
	"path/filepath"
	"testing"

	"github.com/arcavenae/marvel/internal/api"
)

// api.AdapterOwnedEnv names the keys an adapter sets itself, which an account
// env may not declare. api cannot read this package, so this test keeps that
// list from drifting: it launches each adapter that sets keys over the base env
// and requires every key Prepare adds to or changes in it (the constructed
// values with the role's env over them) to be on the list. It does not run in
// parallel, because the opencode case swaps a package-level provider reader.
func TestAdapterOwnedEnvCoversWhatTheAdaptersSet(t *testing.T) {
	home := t.TempDir()
	cases := []struct {
		name string
		ctx  func(t *testing.T) *LaunchContext
		a    Adapter
		want string // a key Prepare must set, so the case is not vacuous
	}{
		{"codex", func(t *testing.T) *LaunchContext {
			c := testContext()
			c.Session.Runtime = api.Runtime{Name: "codex", Command: "codex"}
			c.Role.Runtime = c.Session.Runtime
			return c
		}, &Codex{}, "CODEX_HOME"},
		{"goose", func(t *testing.T) *LaunchContext { return gooseContext(t, nil) }, &Goose{}, "GOOSE_PATH_ROOT"},
		{"opencode", func(t *testing.T) *LaunchContext {
			return openCodeCtx(t, api.RuntimeModeHeadless, "lmstudio", "http://127.0.0.1:1234", "")
		}, &OpenCode{}, "XDG_DATA_HOME"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tc.ctx(t)
			ctx.HarnessHomePath = filepath.Join(home, tc.name)
			res, err := tc.a.Prepare(ctx)
			if err != nil {
				t.Fatalf("prepare: %v", err)
			}
			base := baseEnv(ctx)
			set := map[string]bool{}
			for k, v := range res.Env {
				if bv, ok := base[k]; !ok || bv != v {
					set[k] = true
				}
			}
			for k := range set {
				if !api.AdapterOwnedEnv(k) {
					t.Errorf("%s sets %s itself, but api.AdapterOwnedEnv does not list it", tc.name, k)
				}
			}
			if !set[tc.want] {
				t.Errorf("%s: Prepare did not set %s over the base env, so this guard saw nothing; set = %v", tc.name, tc.want, set)
			}
		})
	}
}
