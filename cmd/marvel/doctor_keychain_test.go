package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/shorttmp"

	"github.com/arcavenae/marvel/internal/api"
)

func keychainOf(a api.KeychainAccess, err error) func() (api.KeychainAccess, error) {
	return func() (api.KeychainAccess, error) { return a, err }
}

func doctorWithKeychain(t *testing.T, read func() (api.KeychainAccess, error)) (string, int) {
	t.Helper()
	in := fakeHost(t)
	in.Keychain = read
	return doctorRun(in)
}

// A daemon whose session reads the login keychain is a PASS that says whose
// session was asked.
func TestDoctorKeychainPassesWhenTheDaemonCanRead(t *testing.T) {
	out, failed := doctorWithKeychain(t, keychainOf(api.KeychainAccess{Supported: true, Readable: true}, nil))
	l := lineWith(out, "keychain")
	if !strings.HasPrefix(l, "PASS") || !strings.Contains(l, "daemon") {
		t.Errorf("keychain line = %q, want a PASS naming the daemon's session\n%s", l, out)
	}
	if failed != 0 {
		t.Errorf("failed = %d, want 0\n%s", failed, out)
	}
}

// A daemon whose session cannot is a FAIL, with the fix that finding-041 gives:
// start the daemon from a login terminal.
func TestDoctorKeychainFailsWhenTheDaemonCannotRead(t *testing.T) {
	out, failed := doctorWithKeychain(t, keychainOf(api.KeychainAccess{Supported: true, Readable: false}, nil))
	l := lineWith(out, "keychain")
	if !strings.HasPrefix(l, "FAIL") {
		t.Fatalf("keychain line = %q, want a FAIL\n%s", l, out)
	}
	if failed != 1 {
		t.Errorf("failed = %d, want 1\n%s", failed, out)
	}
	if !strings.Contains(out, "login terminal") || !strings.Contains(out, "admin guide") {
		t.Errorf("the fix line does not name a login terminal and the admin guide\n%s", out)
	}
}

// Off macOS there is no login keychain to ask, so the line is a SKIP and fails
// nothing.
func TestDoctorKeychainSkipsWhereThereIsNone(t *testing.T) {
	out, failed := doctorWithKeychain(t, keychainOf(api.KeychainAccess{}, nil))
	if l := lineWith(out, "keychain"); !strings.HasPrefix(l, "SKIP") {
		t.Errorf("keychain line = %q, want a SKIP\n%s", l, out)
	}
	if failed != 0 {
		t.Errorf("failed = %d, want 0\n%s", failed, out)
	}
}

// A daemon that does not answer, or a remote one that was not dialed, is a SKIP
// and says so; it is not a failure of the keychain.
func TestDoctorKeychainSkipsWhenNoDaemonAnswers(t *testing.T) {
	for _, err := range []error{errors.New("connection refused"), errRemoteNotDialed} {
		out, failed := doctorWithKeychain(t, keychainOf(api.KeychainAccess{}, err))
		if l := lineWith(out, "keychain"); !strings.HasPrefix(l, "SKIP") {
			t.Errorf("err %v: keychain line = %q, want a SKIP\n%s", err, l, out)
		}
		if failed != 0 {
			t.Errorf("err %v: failed = %d, want 0\n%s", err, failed, out)
		}
	}
}

// With no read wired the check writes nothing, so a caller that does not set it
// sees the report it saw before.
func TestDoctorKeychainWritesNothingWithoutARead(t *testing.T) {
	out, _ := doctorWithKeychain(t, nil)
	if l := lineWith(out, "keychain"); l != "" {
		t.Errorf("keychain line = %q with no read wired, want none", l)
	}
}

// The command wires the read for the real host, so marvel doctor asks the
// daemon without a flag.
func TestHostDoctorInputWiresTheKeychainRead(t *testing.T) {
	t.Setenv("MARVEL_HOME", shorttmp.Dir(t))
	in, err := hostDoctorInput(nil, false)
	if err != nil {
		t.Fatalf("hostDoctorInput: %v", err)
	}
	if in.Keychain == nil {
		t.Error("hostDoctorInput left Keychain nil")
	}
}
