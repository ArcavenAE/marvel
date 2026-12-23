//go:build !darwin

package api

import "path/filepath"

// RealPath follows every link in path. write_paths is refused off darwin, so
// this serves only the tests of the checks.
func RealPath(path string) (string, error) { return filepath.EvalSymlinks(path) }
