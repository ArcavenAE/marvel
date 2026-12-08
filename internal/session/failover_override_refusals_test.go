package session

import (
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/paths"
)

// The account env an override lays onto a fresh spawn passes the same refusals
// as a role's own env (MergeDeclaredEnv): the identity credentials, a literal
// bearer, and where the seat reaches marvel. A key refused from the role env
// must also be refused from the account env, so FO6 opens no path around them
// (review 6232584438, F1).

func refusedEnvKeys() []string {
	keys := append([]string{}, api.CredentialKeys()...)
	keys = append(keys, "NATS_URL", "MARVEL_SOCKET", paths.HomeEnv, "ANTHROPIC_API_KEY", "OPENAI_API_KEY")
	return keys
}

func TestARefusedKeyIsRefusedFromTheAccountEnvAsFromTheRoleEnv(t *testing.T) {
	t.Parallel()
	for _, k := range refusedEnvKeys() {
		t.Run(k, func(t *testing.T) {
			t.Parallel()
			probe := "probe-" + k

			// The control: the same key on the role's own env is refused, so the
			// plan holds whatever marvel built for it, never the probe.
			ctl := overrideManager(t)
			own := sessionFor("worker", "claude")
			own.Runtime.Env = map[string]string{k: probe}
			want, had := ctl.planLaunch(own).env[k]
			if had && want == probe {
				t.Fatalf("control: role env %s reached the plan as %q; the role env should refuse it", k, want)
			}

			// The same key on the account an override puts the role onto.
			mgr := overrideManager(t)
			acct := api.Account{Name: "acct-c", Harness: "claude", Metered: true, Env: map[string]string{k: probe}}
			if err := mgr.store.PutAccount(&acct); err != nil {
				t.Fatal(err)
			}
			if err := mgr.store.PutFailoverOverride(&api.FailoverOverride{
				Workspace: "acme", Policy: "squad-off-a", Team: "squad", Roles: []string{"worker"},
				From: "acct-a", To: "acct-c", SetAt: time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}
			got, gotHad := mgr.planLaunch(sessionFor("worker", "claude")).env[k]
			if gotHad != had || got != want {
				t.Errorf("account env %s: plan holds (%q, set=%v), want what the role env leaves, (%q, set=%v)", k, got, gotHad, want, had)
			}
		})
	}
}
