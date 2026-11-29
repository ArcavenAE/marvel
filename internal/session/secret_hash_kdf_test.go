package session

import "testing"

// A launch stores a hash of the bus password so a later pass can tell whether
// the file still holds what was written. That hash must not be the bare hex
// sha256 of the password (CodeQL go/weak-sensitive-data-hashing, alert 38), and
// it must still give the same value for the same input on every call, so the
// stored and the current values compare across daemon restarts.
func TestTheStoredPassFileHashIsNotThePlainSha256AndIsStable(t *testing.T) {
	mgr := busTokenManager(t)

	live, _, _ := launched(t, mgr)

	if live.PassFileHash == "" {
		t.Fatalf("PassFileHash is empty after a launch, want a hash of the password written")
	}
	if live.PassFileHash == sha256Hex(testBusPass) {
		t.Errorf("PassFileHash = %q is the plain sha256 of the password, want a derived hash", live.PassFileHash)
	}
	if got := hashSecret(testBusPass); got != live.PassFileHash {
		t.Errorf("hashSecret(password) = %q, want the stored PassFileHash %q", got, live.PassFileHash)
	}
	if a, b := hashSecret(testBusPass), hashSecret(testBusPass); a != b {
		t.Errorf("hashSecret gave %q then %q for one input, want the same value twice", a, b)
	}
	if hashSecret(testBusPass) == hashSecret(testBusPass+"x") {
		t.Errorf("hashSecret gave one value for two different inputs")
	}
}
