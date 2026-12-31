//go:build darwin

package session

import (
	"os"
	"path/filepath"
	"testing"
)

// The same case under the real sandbox-exec: the plain command can write its
// private home and its workdir, and is refused a write anywhere else.
func TestAPlainHeadlessRoleStartsFinishesAndIsContained(t *testing.T) {
	exe := realSandboxExec(t)
	r := newSandboxSpawnRig(t)
	r.mgr.SandboxExec = exe
	// The profile matches resolved paths, and a test temp directory is under a link.
	homes, err := filepath.EvalSymlinks(r.mgr.HarnessHomeDir)
	if err != nil {
		t.Fatal(err)
	}
	r.mgr.HarnessHomeDir = homes
	writeFile(t, r.profile, "(version 1)\n(allow default)\n(deny file-write*)\n"+
		"(allow file-write* (subpath (param \"SESSION_DIR\")) (subpath (param \"WORKDIR\")) (subpath \"/dev\"))\n", 0o644)
	outside := filepath.Join(r.out, "escaped")
	runPlainHeadless(t, r, "echo x > '"+outside+"'\n"+
		"echo x > \"$MARVEL_SEAT_HOME/in\" && echo x > home-ok\necho x > finished")
	for _, name := range []string{"home-ok", "finished"} {
		if _, err := os.Stat(filepath.Join(r.work, name)); err != nil {
			t.Errorf("%s was not written in the workdir: %v", name, err)
		}
	}
	if _, err := os.Lstat(outside); err == nil {
		t.Error("a write outside the profile's allowed paths succeeded")
	}
}
