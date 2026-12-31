package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/arcavenae/marvel/internal/config"
)

// Every command that writes the config takes one lock, held from its read to
// its rename.

// holdConfigLock takes the lock beside file, as another command would.
func holdConfigLock(t *testing.T, file string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(file+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("lock %s: %v", f.Name(), err)
	}
	var once sync.Once
	release = func() { once.Do(func() { _ = f.Close() }) }
	t.Cleanup(release)
	return release
}

// startWaiting runs fn and returns once it is waiting for the lock. ok is false
// when it finished instead.
func startWaiting(t *testing.T, fn func() error) (done <-chan error, ok bool) {
	t.Helper()
	waiting := make(chan struct{}, 1)
	old := config.OnLockWait
	config.OnLockWait = func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}
	t.Cleanup(func() { config.OnLockWait = old })
	finished := make(chan error, 1)
	go func() { finished <- fn() }()
	select {
	case <-waiting:
		return finished, true
	case err := <-finished:
		finished <- err
		return finished, false
	case <-time.After(30 * time.Second):
		t.Fatal("the command neither finished nor waited for the lock")
		return nil, false
	}
}

// setVarUnheld changes the config as the lock's holder would.
func setVarUnheld(t *testing.T, name string) {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Companies.Vars == nil {
		cfg.Companies.Vars = map[string]string{}
	}
	cfg.Companies.Vars[name] = "kept"
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
}

func hasCluster(t *testing.T, name string) bool {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cl, err := cfg.GetCluster(name)
	return err == nil && cl != nil
}

func TestClusterCommandsWaitForTheConfigLock(t *testing.T) {
	cmdRun := func(args ...string) func() error {
		return func() error { _, err := runConfigCmd(args...); return err }
	}
	for name, tc := range map[string]struct {
		run  func() error
		took func(t *testing.T, e *repointEnv) bool
	}{
		"add-cluster": {
			cmdRun("add-cluster", "third", "/run/third.sock"),
			func(t *testing.T, _ *repointEnv) bool { return hasCluster(t, "third") },
		},
		"remove-cluster": {
			cmdRun("remove-cluster", "other"),
			func(t *testing.T, _ *repointEnv) bool { return !hasCluster(t, "other") },
		},
		"use-cluster": {
			cmdRun("use-cluster", "other"),
			func(t *testing.T, _ *repointEnv) bool {
				cfg, err := config.Load()
				if err != nil {
					t.Fatal(err)
				}
				return cfg.CurrentCluster == "other"
			},
		},
		"repoint": {
			func() error {
				return runRepoint(io.Discard, strings.NewReader("y\n"), true, "prod", repointNew)
			},
			func(t *testing.T, e *repointEnv) bool { return e.cluster(t, "prod").Server == repointNew },
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newRepointEnv(t)
			t.Setenv("MARVEL_HOME", "")
			e.presented["10.0.0.77:6785"] = e.recorded
			release := holdConfigLock(t, filepath.Join(e.home, ".marvel", "config.yaml"))
			done, waited := startWaiting(t, tc.run)
			if !waited {
				t.Errorf("%s finished while another writer held the lock", name)
			}
			setVarUnheld(t, "holder")
			release()
			if err := <-done; err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if !tc.took(t, e) || companiesNow(t).Vars["holder"] != "kept" {
				t.Errorf("%s: its change or the holder's is lost:\n%s", name, e.file(t, "config.yaml"))
			}
		})
	}
}

func TestAnOlderCommandAndANewOneAtOnceLoseNeither(t *testing.T) {
	configHome(t, plainConfig)
	const n = 15
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := runConfigCmd("add-cluster", fmt.Sprintf("c%d", i), "/run/c.sock"); err != nil {
				t.Errorf("add-cluster c%d: %v", i, err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := runConfigCmd("vars", "set", fmt.Sprintf("v%d", i), "x"); err != nil {
				t.Errorf("set v%d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Clusters) != n+1 || len(cfg.Companies.Vars) != n {
		t.Errorf("%d clusters and %d vars, want %d and %d", len(cfg.Clusters), len(cfg.Companies.Vars), n+1, n)
	}
}

// duringQuestion answers yes after change has run, as when another command
// writes while the person reads the prompt.
type duringQuestion struct {
	change func()
	answer io.Reader
}

func (d *duringQuestion) Read(p []byte) (int, error) {
	if d.change != nil {
		d.change()
		d.change = nil
	}
	return d.answer.Read(p)
}

func repointWhile(t *testing.T, change func()) error {
	t.Helper()
	var out bytes.Buffer
	return runRepoint(&out, &duringQuestion{change, strings.NewReader("y\n")}, true, "prod", repointNew)
}

func TestRepointKeepsAChangeMadeDuringTheQuestion(t *testing.T) {
	e := newRepointEnv(t)
	e.presented["10.0.0.77:6785"] = e.recorded
	if err := repointWhile(t, func() { setVarUnheld(t, "meanwhile") }); err != nil {
		t.Fatal(err)
	}
	if companiesNow(t).Vars["meanwhile"] != "kept" || e.cluster(t, "prod").Server != repointNew {
		t.Errorf("a change is lost:\n%s", e.file(t, "config.yaml"))
	}
}

func TestRepointRefusesWhenTheAddressChangedDuringTheQuestion(t *testing.T) {
	for name, args := range map[string][]string{
		"moved":   {"add-cluster", "prod", "mrvl://op@10.0.0.42:6785"},
		"removed": {"remove-cluster", "prod"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newRepointEnv(t)
			e.presented["10.0.0.77:6785"] = e.recorded
			var after string
			err := repointWhile(t, func() {
				if _, err := runConfigCmd(args...); err != nil {
					t.Error(err)
				}
				after = e.state(t)
			})
			if err == nil {
				t.Error("repoint went on over a cluster that changed under it")
			}
			if got := e.state(t); got != after {
				t.Errorf("a refused repoint wrote:\n%s", got)
			}
		})
	}
}

func TestHomesLinkedToOneConfigShareItsLock(t *testing.T) {
	home, path := configHome(t, plainConfig)
	shared := filepath.Join(home, "shared.yaml")
	if err := os.Rename(path, shared); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, path); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"vars", "set", "a", "b"}, {"add-cluster", "c", "/run/c.sock"}} {
		release := holdConfigLock(t, shared)
		done, waited := startWaiting(t, func() error { _, err := runConfigCmd(args...); return err })
		if !waited {
			t.Errorf("config %s did not wait for the lock beside the linked file", args[0])
		}
		release()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

// A config with a name no cluster may have is what remove-cluster is for.
func TestRemoveClusterStillTakesABadNameOut(t *testing.T) {
	configHome(t, "clusters:\n    - name: local\n    - name: \"a b\"\ncurrent_cluster: local\n")
	mustRun(t, "remove-cluster", "a b")
	if cfg, err := config.Load(); err != nil || len(cfg.Clusters) != 1 {
		t.Errorf("after remove-cluster: %v", err)
	}
}

// pointLink makes the link at path name target, replacing what it named.
func pointLink(t *testing.T, path, target string) {
	t.Helper()
	next := path + ".next"
	if err := os.Symlink(target, next); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
}

// The lock is beside the file the link named; writing another under it would
// leave that other file unguarded.
func TestALinkMovedWhileACommandWaitsIsRefused(t *testing.T) {
	for name, args := range map[string][]string{
		"a new command":     {"vars", "set", "a", "b"},
		"a cluster command": {"add-cluster", "c", "/run/c.sock"},
	} {
		t.Run(name, func(t *testing.T) {
			home, path := configHome(t, plainConfig)
			first, second := filepath.Join(home, "first.yaml"), filepath.Join(home, "second.yaml")
			for _, f := range []string{first, second} {
				if err := os.WriteFile(f, []byte(plainConfig), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			pointLink(t, path, first)
			release := holdConfigLock(t, first)
			done, waited := startWaiting(t, func() error { _, err := runConfigCmd(args...); return err })
			if !waited {
				t.Fatal("the command did not wait")
			}
			pointLink(t, path, second)
			release()
			if err := <-done; err == nil {
				t.Error("the command wrote after the link moved")
			}
			for _, f := range []string{first, second} {
				if got := fileText(t, f); got != plainConfig {
					t.Errorf("%s was written:\n%s", filepath.Base(f), got)
				}
			}
		})
	}
}

func TestANonTextKeyIsNamedInTheRefusal(t *testing.T) {
	_, path := configHome(t, plainConfig+"companies:\n    vars: {8080: x}\n")
	mustRefuse(t, path, "companies.vars holds a key that is not text", "vars", "set", "a", "b")
	_, path = configHome(t, plainConfig+"companies:\n    true: x\n")
	mustRefuse(t, path, "companies holds a key that is not text", "vars", "set", "a", "b")
}
