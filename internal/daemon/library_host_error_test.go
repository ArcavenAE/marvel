package daemon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arcavenae/marvel/internal/paths"
)

// A config that does not parse is named, and none of its text is repeated: the
// message is kept in a hold.
func TestAConfigParseErrorNamesTheFileOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MARVEL_HOME", "")
	layout, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(layout.Config()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.Config(), []byte("companies: marker-config-51ab\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = libraryHost{}.Accepted()
	if err == nil {
		t.Fatal("no error for a config that does not parse")
	}
	if strings.Contains(err.Error(), "marker-config") || !strings.Contains(err.Error(), layout.Config()) {
		t.Errorf("error = %q, want the file named and none of its text", err)
	}
	// It may be a file half written, so it counts as a read that can work later.
	var path *fs.PathError
	if !errors.As(err, &path) {
		t.Errorf("error %q is not a read error", err)
	}
}
