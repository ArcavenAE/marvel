package session

import "testing"

// The pass compares the bus password's hash with the record, and the hash is
// PBKDF2 at 100,000 rounds. Guard: it is derived once per distinct password,
// not once per pass, and a rotated password is derived again.
func TestThePassDerivesThePasswordHashOncePerDistinctPassword(t *testing.T) {
	held := testBusPass
	mgr := busTokenManager(t)
	mgr.Bus = rotatingBus{pw: &held}
	liveSeat(t, mgr, true)
	calls := 0
	mgr.secretHasher = func(v string) string {
		calls++
		return hashSecret(v)
	}

	mgr.RestoreSecretFiles()
	if calls != 1 {
		t.Errorf("hash derivations after the first pass = %d, want 1", calls)
	}
	mgr.RestoreSecretFiles()
	if calls != 1 {
		t.Errorf("hash derivations after a second pass with the password unchanged = %d, want still 1", calls)
	}

	held = "rotated-pw"
	mgr.RestoreSecretFiles()
	if calls != 2 {
		t.Errorf("hash derivations after the password rotated = %d, want 2 (the cache must miss on a new password)", calls)
	}
}
