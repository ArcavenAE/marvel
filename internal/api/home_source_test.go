package api

import "testing"

func TestHomeSourceIsAClosedSet(t *testing.T) {
	t.Parallel()
	for _, ok := range []HomeSource{"", HomeFromRole, HomeFromTmux, HomeFromAccount, HomeNone, HomeUnknown} {
		var s Session
		if err := s.SetHome(ok, "/p"); err != nil {
			t.Errorf("SetHome(%q) refused: %v", ok, err)
		}
		if s.HomeSource != ok || s.HomePath != "/p" {
			t.Errorf("stored (%q, %q) after SetHome(%q)", s.HomeSource, s.HomePath, ok)
		}
	}
	s := Session{HomeSource: HomeNone}
	if err := s.SetHome("/logins/x", "/p"); err == nil {
		t.Error("a word outside the set was accepted")
	}
	if s.HomeSource != HomeNone || s.HomePath != "" {
		t.Errorf("a refused word changed the record to (%q, %q)", s.HomeSource, s.HomePath)
	}
}

func TestValidAmbientBearerAcceptsProfile(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"profile", "api-key+profile", "api-key+auth-token+oauth-token+profile"} {
		if !ValidAmbientBearer(v) {
			t.Errorf("ValidAmbientBearer(%q) = false", v)
		}
	}
}

// A record from before the source stamp keeps its own key, so it does not join a
// declared account (the effect of marvel#1756).
func TestAnUnstampedRecordDoesNotJoinADeclaredAccount(t *testing.T) {
	t.Parallel()
	old := Session{Runtime: Runtime{Name: "claude"}, BackendResolved: BackendDefaultName}
	declared := Account{Name: "a", Harness: "claude"}
	if got := AccountKeyOf(old).CredentialSource; got != BackendCredentialUnknown {
		t.Errorf("an unstamped record's key carries source %q, want none", got)
	}
	if AccountKeyOf(old) == declared.AccountKey() {
		t.Error("an unstamped record joined a declared account")
	}
}
