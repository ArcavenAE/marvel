//go:build darwin

package api

import (
	"path/filepath"
	"testing"
)

// The data volume has a second spelling of every path.
func TestWritePathsRefusesTheDataVolumeSpelling(t *testing.T) {
	t.Parallel()
	r := newScopeRig(t)
	r.refused(r.manifest("/System/Volumes/Data"+r.host.Home), nil, r.host.Home)
}

// The default file system ignores letter case.
func TestWritePathsRefusesMarvelHomeInAnotherCase(t *testing.T) {
	t.Parallel()
	r := newScopeRig(t)
	r.refused(r.manifest(filepath.Join(r.host.Home, ".Marvel")), nil, ".marvel")
}
