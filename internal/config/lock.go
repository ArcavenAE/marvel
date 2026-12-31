package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// OnLockWait is called when a change finds the config lock held, before it
// waits. It does nothing outside a test, which uses it to know that a command
// is waiting.
var OnLockWait = func() {}

// lockWait is how long a change waits for the lock; callerUID is who is
// writing. A test sets them.
var (
	lockWait  = 5 * time.Second
	callerUID = os.Geteuid
)

// lockConfig takes the lock every writer of the config at path holds from its
// read to its rename. It sits beside the file a linked config names, so homes
// that share one file share the lock. The lock file stays: removing it would
// let two writers lock two files.
func lockConfig(path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create config directory: %w", err)
	}
	target, err := linkTarget(path)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(target+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		OnLockWait()
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock %s: %w", f.Name(), err)
	}
	return func() { _ = f.Close() }, nil
}

// Update loads the config, runs change on it and saves it, holding the config
// lock throughout. change gets the error Load returned beside a config it
// could still parse, and decides whether to go on. An error from change leaves
// the file alone.
func Update(change func(cfg *Config, loadErr error) error) error {
	path, err := configPath()
	if err != nil {
		return err
	}
	unlock, err := lockConfig(path)
	if err != nil {
		return err
	}
	defer unlock()
	cfg, loadErr := Load()
	if cfg == nil {
		return loadErr
	}
	if err := change(cfg, loadErr); err != nil {
		return err
	}
	return Save(cfg)
}
