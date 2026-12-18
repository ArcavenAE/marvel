package daemon

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// cpPolicyMaxBytes bounds the policy read. The file is a short TOML table.
const cpPolicyMaxBytes = 64 << 10

// readPolicy reads the owner's policy for one call (A1, A2). It opens the file
// once, with O_NOFOLLOW and O_NONBLOCK so a link is refused and a FIFO cannot
// hang the open, and checks and parses that one descriptor, so the file that
// was checked is the file that was read. The file must be a regular file owned
// by a user other than the daemon's and not writable by the daemon, and so must
// every directory from its parent up to the root, asked of the kernel through
// the Writable seam and not read off the mode bits. A refusal names which check
// failed and never a path.
func (g *cpGuard) readPolicy() (cpPolicy, *cpRefusal) {
	if g.policyPath == "" {
		return cpPolicy{}, cpRefuseCheck("A2", "no-path", "no policy path is configured")
	}
	f, err := os.OpenFile(g.policyPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return cpPolicy{}, cpRefuseCheck("A2", "absent", "the policy file is absent")
	case errors.Is(err, syscall.ELOOP):
		return cpPolicy{}, cpRefuseCheck("A1", "link", "the policy path is a link")
	case err != nil:
		return cpPolicy{}, cpRefuseCheck("A1", "unreadable", "the policy file cannot be opened")
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	switch {
	case err != nil:
		return cpPolicy{}, cpRefuseCheck("A1", "unreadable", "the policy file cannot be read")
	case !fi.Mode().IsRegular():
		return cpPolicy{}, cpRefuseCheck("A1", "kind", "the policy is not a regular file")
	case fi.Size() > cpPolicyMaxBytes:
		return cpPolicy{}, cpRefuseCheck("A1", "size", "the policy file is too large")
	case g.env.OwnerOf(fi) == g.env.UID():
		return cpPolicy{}, cpRefuseCheck("A1", "owner", "the policy file is owned by the daemon's user")
	}
	if g.env.Hook != nil {
		g.env.Hook("policy-opened")
	}
	resolved, err := filepath.EvalSymlinks(g.policyPath)
	if err != nil {
		return cpPolicy{}, cpRefuseCheck("A1", "unreadable", "the policy path cannot be resolved")
	}
	// The configured path must be its own real path, so a link in a parent
	// component is refused and not walked past, and the file it names must be
	// the one the descriptor holds, so a swap between the open and the resolve
	// is caught.
	if resolved != g.policyPath {
		return cpPolicy{}, cpRefuseCheck("A1", "real-path", "the policy path is not its own real path")
	}
	if rfi, err := os.Stat(resolved); err != nil || !os.SameFile(rfi, fi) {
		return cpPolicy{}, cpRefuseCheck("A1", "changed", "the policy file changed while it was read")
	}
	switch w, err := g.env.Writable(resolved); {
	case err != nil:
		return cpPolicy{}, cpRefuseCheck("A1", "access", "the kernel could not say whether the daemon can write the policy file")
	case w:
		return cpPolicy{}, cpRefuseCheck("A1", "writable", "the policy file is writable by the daemon's user")
	}
	for dir := filepath.Dir(resolved); ; {
		di, err := os.Stat(dir)
		w, werr := g.env.Writable(dir)
		switch {
		case err != nil:
			return cpPolicy{}, cpRefuseCheck("A1", "parent", "a parent directory of the policy cannot be checked")
		case g.env.OwnerOf(di) == g.env.UID():
			return cpPolicy{}, cpRefuseCheck("A1", "parent-owner", "a parent directory of the policy is owned by the daemon's user")
		case werr != nil:
			return cpPolicy{}, cpRefuseCheck("A1", "access", "the kernel could not say whether the daemon can write a parent directory of the policy")
		case w:
			return cpPolicy{}, cpRefuseCheck("A1", "parent-writable", "a parent directory of the policy is writable by the daemon's user")
		}
		up := filepath.Dir(dir)
		if up == dir {
			break
		}
		dir = up
	}
	data, err := io.ReadAll(io.LimitReader(f, cpPolicyMaxBytes+1))
	switch {
	case err != nil:
		return cpPolicy{}, cpRefuseCheck("A1", "unreadable", "the policy file cannot be read")
	case len(data) > cpPolicyMaxBytes:
		return cpPolicy{}, cpRefuseCheck("A1", "size", "the policy file is too large")
	}
	p, err := decodeCPPolicy(data)
	if err != nil {
		check := "decode"
		var bad *cpBadValue
		if errors.As(err, &bad) {
			check = "value"
		}
		return cpPolicy{}, cpRefuseCheck("A1", check, err.Error())
	}
	if !p.Enabled {
		return cpPolicy{}, cpRefuseCheck("A2", "off", "the policy does not set enabled = true")
	}
	return p, nil
}
