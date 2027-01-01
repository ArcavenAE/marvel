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

// One version that cannot be read does not hide the others.
func TestResolveKeepsTheVersionsItCanRead(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every folder")
	}
	root := t.TempDir()
	installVersion(t, root, "x", "1", map[string]string{"company.toml": stubToml})
	bad := installVersion(t, root, "x", "2", map[string]string{"company.toml": stubToml})
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bad, 0o700) })
	env := &fakeEnv{roots: []string{root}}

	if _, err := Resolve(env, exactPin("x", "1")); err != nil {
		t.Errorf("a healthy pinned version: %v", err)
	}
	setCurrent(t, root, "1")
	if _, err := Resolve(env, namePin()); err != nil {
		t.Errorf("a healthy version through current: %v", err)
	}
	var path *fs.PathError
	if _, err := Resolve(env, exactPin("x", "2")); !errors.As(err, &path) {
		t.Errorf("a pin of the unreadable version: %v, want the read error", err)
	}
	if err := os.Chmod(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	// Control: with nothing failing to read, an absent pin keeps its refusal.
	if _, err := Resolve(env, exactPin("x", "3")); err == nil || errors.As(err, &path) {
		t.Errorf("an absent pin: %v, want its refusal", err)
	}
}
