package daemon

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// cpPolicy is the owner's cp policy (docs/design/marvel-cp.md, A1 to A3). K1's
// list is not a policy field and never will be: it is fixed (V7), so a key that
// names it is an unknown key like any other, and so is a size cap (R4 rules
// none).
//
// The file reads as one table per workspace:
//
//	enabled = true
//
//	[workspaces.<name>]
//	jail = "/absolute/path"
//	directions = ["put", "get"]     # empty or absent: neither
//	refuse_roots = ["/absolute/path"]
//	daily_bytes = 0                 # 0: no budget
//
//	[[workspaces.<name>.callers]]
//	id = "SHA256:..."               # a key fingerprint, or the word local
//	directions = ["put"]
//	put_prefixes = ["in"]           # optional; empty: the whole jail
//	get_prefixes = ["out"]
type cpPolicy struct {
	Enabled    bool                         `toml:"enabled"`
	Workspaces map[string]cpWorkspacePolicy `toml:"workspaces"`
}

type cpWorkspacePolicy struct {
	Jail        string           `toml:"jail"`
	Directions  []string         `toml:"directions"`
	RefuseRoots []string         `toml:"refuse_roots"`
	DailyBytes  int64            `toml:"daily_bytes"`
	Callers     []cpCallerPolicy `toml:"callers"`
}

type cpCallerPolicy struct {
	ID          string   `toml:"id"`
	Directions  []string `toml:"directions"`
	PutPrefixes []string `toml:"put_prefixes"`
	GetPrefixes []string `toml:"get_prefixes"`
}

// decodeCPPolicy reads a policy strictly (A1): an unknown key anywhere refuses
// it and names the key, a bad value refuses it and names the field, and a
// refused policy comes back off. A parse error names neither the text nor its
// position, since the file's contents stay out of every message.
func decodeCPPolicy(data []byte) (cpPolicy, error) {
	var p cpPolicy
	md, err := toml.Decode(string(data), &p)
	if err != nil {
		return cpPolicy{}, errors.New("the cp policy is not valid TOML")
	}
	if u := md.Undecoded(); len(u) > 0 {
		return cpPolicy{}, fmt.Errorf("the cp policy has an unknown key %q", u[0].String())
	}
	if err := p.validate(); err != nil {
		return cpPolicy{}, err
	}
	return p, nil
}

// cpBadValue is a policy value the daemon cannot use. It names the field and
// leaves the value out.
type cpBadValue struct{ field string }

func (e *cpBadValue) Error() string { return "the cp policy has a bad value for " + e.field }

func (p cpPolicy) validate() error {
	for _, w := range p.Workspaces {
		if w.Jail != "" && !filepath.IsAbs(w.Jail) {
			return &cpBadValue{"jail"}
		}
		if !cpDirectionsOK(w.Directions) {
			return &cpBadValue{"directions"}
		}
		if w.DailyBytes < 0 {
			return &cpBadValue{"daily_bytes"}
		}
		for _, r := range w.RefuseRoots {
			if !filepath.IsAbs(r) {
				return &cpBadValue{"refuse_roots"}
			}
		}
		for _, c := range w.Callers {
			if c.ID == "" {
				return &cpBadValue{"callers.id"}
			}
			if !cpDirectionsOK(c.Directions) {
				return &cpBadValue{"callers.directions"}
			}
			for _, pre := range slices.Concat(c.PutPrefixes, c.GetPrefixes) {
				if checkCPName(pre) != nil {
					return &cpBadValue{"callers prefixes"}
				}
			}
		}
	}
	return nil
}

func cpDirectionsOK(ds []string) bool {
	for _, d := range ds {
		if d != "put" && d != "get" {
			return false
		}
	}
	return true
}

func cpHasDirection(ds []string, d string) bool { return slices.Contains(ds, d) }

// cpInPrefixes reports whether rel is one of the prefixes or inside one. No
// prefixes means the whole jail.
func cpInPrefixes(rel string, prefixes []string) bool {
	if len(prefixes) == 0 {
		return true
	}
	for _, p := range prefixes {
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}
