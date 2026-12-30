//go:build darwin || linux

package api

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Guard: FingerprintOf reads the stat record. A chmod moves ctime and leaves the
// inode and size, so a restore can tell a touched file from a replaced one, and
// the inode and size equal the syscall's own values.
func TestFingerprintOfReadsTheStatRecord(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	lstat := func() (os.FileInfo, FileStat) {
		fi, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		fp, ok := FingerprintOf(fi)
		if !ok {
			t.Fatal("no stat record")
		}
		return fi, fp
	}
	fi, before := lstat()
	st := fi.Sys().(*syscall.Stat_t)
	if before.Ino != uint64(st.Ino) || before.Size != st.Size || before.Size != int64(len("secret")) { //nolint:unconvert // Ino is uint64 on these targets, kept so the check holds elsewhere
		t.Errorf("fingerprint %+v does not match the stat record (ino %d size %d)", before, st.Ino, st.Size)
	}

	time.Sleep(20 * time.Millisecond) // past a coarse ctime tick
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	_, after := lstat()

	if after.CtimeNs == before.CtimeNs {
		t.Error("a chmod did not change CtimeNs")
	}
	if after.Ino != before.Ino || after.Size != before.Size {
		t.Errorf("a chmod changed the inode or size: %+v then %+v", before, after)
	}
}
