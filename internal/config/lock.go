package config

import (
	"errors"
	"fmt"
	"io/fs"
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
// let two writers lock two files. It waits lockWait and no longer, and refuses
// a config another user owns before it makes anything beside it.
func lockConfig(path string) (target string, unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", nil, fmt.Errorf("create config directory: %w", err)
	}
	target, err = linkTarget(path)
	if err != nil {
		return "", nil, err
	}
	if err := ownedByCaller(target); err != nil {
		return "", nil, err
	}
	f, err := os.OpenFile(target+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if errors.Is(err, fs.ErrPermission) {
		return "", nil, fmt.Errorf("the folder %s must be writable, and its lock file yours and writable: %w", filepath.Dir(target), err)
	}
	if err != nil {
		return "", nil, err
	}
	start := time.Now()
	for waiting := false; ; {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Since(start) > lockWait {
			break
		}
		if !waiting {
			waiting = true
			OnLockWait()
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		_ = f.Close()
		return "", nil, fmt.Errorf("lock %s, which another command may hold: %w", f.Name(), err)
	}
	// The link may have been pointed elsewhere while this waited: that file
	// has its own lock.
	now, err := linkTarget(path)
	if err == nil && now != target {
		err = fmt.Errorf("%s was pointed from %s to %s while this command waited; nothing was written", path, target, now)
	}
	if err != nil {
		_ = f.Close()
		return "", nil, err
	}
	return target, func() { _ = f.Close() }, nil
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
	target, unlock, err := lockConfig(path)
	if err != nil {
		return err
	}
	defer unlock()
	cfg, loadErr := loadFile(target)
	if cfg == nil {
		return loadErr
	}
	if err := change(cfg, loadErr); err != nil {
		return err
	}
	data, err := marshal(cfg)
	if err != nil {
		return err
	}
	return writeTarget(target, data)
}

// ownedByCaller refuses a file another user owns: the rename would hand it to
// the caller, and its owner's daemon could no longer read it.
func ownedByCaller(path string) error {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != callerUID() {
		return fmt.Errorf("%s belongs to user %d, not to you, so it is left as it was", path, st.Uid)
	}
	return nil
}
