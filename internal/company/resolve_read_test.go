package company

import (
	"errors"
	"io/fs"
	"os"
	"testing"
)

func unreadable(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	installVersion(t, root, "x", "1", map[string]string{"company.toml": stubToml})
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	return root
}

// A root that cannot be read is a read error, not "not installed".
func TestResolveReportsARootItCannotRead(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every folder")
	}
	_, err := Resolve(&fakeEnv{roots: []string{unreadable(t)}}, exactPin("x", "1"))
	var path *fs.PathError
	if !errors.As(err, &path) {
		t.Fatalf("Resolve = %v, want the read error", err)
	}
	// Control: another root that holds the pin still serves it.
	other := t.TempDir()
	installVersion(t, other, "x", "1", map[string]string{"company.toml": stubToml})
	if _, err := Resolve(&fakeEnv{roots: []string{unreadable(t), other}}, exactPin("x", "1")); err != nil {
		t.Fatalf("with a second root that holds it: %v", err)
	}
}

// A current that cannot be read as a link is a read error; a missing one is
// still refused by its row.
func TestResolveReportsACurrentItCannotRead(t *testing.T) {
	root := t.TempDir()
	installVersion(t, root, "x", "1", map[string]string{"company.toml": stubToml})
	env := &fakeEnv{roots: []string{root}}
	_, err := Resolve(env, namePin())
	var path *fs.PathError
	if err == nil || errors.As(err, &path) {
		t.Fatalf("with no link: %v, want the refusal", err)
	}
	was := readLink
	t.Cleanup(func() { readLink = was })
	readLink = func(name string) (string, error) {
		return "", &fs.PathError{Op: "readlink", Path: name, Err: fs.ErrPermission}
	}
	if _, err := Resolve(env, namePin()); !errors.As(err, &path) {
		t.Fatalf("with an unreadable link: %v, want the read error", err)
	}
}
