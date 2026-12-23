package freehand

// freehand's stream carries no context level. The level and the session's
// running token totals are in .state/meta.json under the session folder, which
// freehand rewrites as the run goes. The folder is named by the seat's own
// stream, so the file is read only under the seat's private home directory.

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// maxMetaBytes bounds the read. A recorded meta.json is about 1 KiB.
const maxMetaBytes = 1 << 20

type sessionMeta struct {
	ModelCalls       int     `json:"model_calls"`
	InputTokens      int     `json:"input_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	OutputTokens     int     `json:"output_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	// CostKnown is false for a model freehand has no price for, where
	// cost_usd reads 0.
	CostKnown bool `json:"cost_known"`
	Level     int  `json:"last_context_tokens"`
}

// readMeta reads the meta.json of the session folder dir, which must be a
// folder directly under home/sessions. home must be a private directory of this
// user. os.Root refuses a link that leads out of it, and O_NONBLOCK keeps a
// FIFO from holding the stream.
func readMeta(home, dir string) (sessionMeta, bool) {
	var m sessionMeta
	if home == "" || dir == "" {
		return m, false
	}
	rel, ok := sessionRel(home, dir)
	if !ok {
		return m, false
	}
	root, ok := openPrivate(home)
	if !ok {
		return m, false
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(filepath.Join(rel, ".state", "meta.json"), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return m, false
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return m, false
	}
	b, err := io.ReadAll(io.LimitReader(f, maxMetaBytes+1))
	if err != nil || len(b) > maxMetaBytes || json.Unmarshal(b, &m) != nil {
		return sessionMeta{}, false
	}
	return m, true
}

// openPrivate opens home when it is a directory, not a link, that this user
// alone can enter. The opened root is compared with what was checked, so
// nothing can be swapped in between.
func openPrivate(home string) (*os.Root, bool) {
	before, err := os.Lstat(home)
	if err != nil || !before.IsDir() || before.Mode().Perm() != 0o700 || !ownedByMe(before) {
		return nil, false
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, false
	}
	if after, err := root.Stat("."); err != nil || !os.SameFile(before, after) {
		_ = root.Close()
		return nil, false
	}
	return root, true
}

// sessionRel is dir relative to home when it is home/sessions/<one name>.
// freehand may name the folder by the resolved form of its home.
func sessionRel(home, dir string) (string, bool) {
	bases := []string{home}
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		bases = append(bases, resolved)
	}
	for _, base := range bases {
		rel, err := filepath.Rel(base, dir)
		if err != nil || filepath.Dir(rel) != "sessions" {
			continue
		}
		if name := filepath.Base(rel); name != "." && name != ".." {
			return rel, true
		}
	}
	return "", false
}
