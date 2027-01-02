package daemon

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestOnlyARegularRecordFileIsRead(t *testing.T) {
	t.Run("a link is not followed", func(t *testing.T) {
		r := followRig(t)
		other := r.write("-other", "elsewhere", recCall(r.ago(9*time.Minute), "c1", "Bash"), recRefused(r.ago(8*time.Minute), "c1", "Deploy"))
		dir := filepath.Join(r.cfg, "projects", "-proj")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, filepath.Join(dir, txSession+".jsonl")); err != nil {
			t.Fatal(err)
		}
		r.w.Once()
		r.wantNoCause()
		if r.recordFed() {
			t.Fatal("fed by a link to another file")
		}
	})
	t.Run("a pipe put there later does not hold the pass", func(t *testing.T) {
		r := followRig(t)
		path := r.write("-proj", txSession, recCall(r.ago(9*time.Minute), "c1", "Bash"), recDone(r.ago(8*time.Minute), "c1"))
		r.pass()
		pipe := path + ".pipe"
		if err := syscall.Mkfifo(pipe, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(pipe, path); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { r.w.Once(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			// Each blocked open returns once a writer comes, before the test ends.
			for released := false; !released; {
				if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = f.Close()
				}
				select {
				case <-done:
					released = true
				case <-time.After(10 * time.Millisecond):
				}
			}
			t.Fatal("the pass was held by a pipe")
		}
		if r.recordFed() {
			t.Fatal("fed by a pipe")
		}
	})
}
