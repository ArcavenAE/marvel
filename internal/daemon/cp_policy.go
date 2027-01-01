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
//	replace = false                 # true: a put may replace a file (O2)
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
	Replace     bool     `toml:"replace"`
}

// decodeCPPolicy reads a policy strictly (A1): an unknown key anywhere refuses
// it and names the key, a bad value refuses it and names the field, and a
// refused policy comes back off. A parse error names neither the text nor its
// position, since the file's contents stay out of every message.
func decodeCPPolicy(data []byte) (cpPolicy, error) {
	var p cpPolicy
	md, err := toml.Decode(string(data), &p)
	if err != nil {
		var pe toml.ParseError
		if errors.As(err, &pe) {
			return cpPolicy{}, errors.New("the cp policy is not valid TOML")
		}
		// Valid TOML whose value does not fit its field, a string for
		// "enabled" for one. The library's text quotes the key and the types,
		// and none of it is repeated here.
		return cpPolicy{}, errors.New("the cp policy has a value of the wrong type")
	}
	if u := md.Undecoded(); len(u) > 0 {
		return cpPolicy{}, fmt.Errorf("the cp policy has an unknown key %q", u[0].String())
	}
	// The library matches a key to a field without regard to case and counts it
	// decoded, so Undecoded() cannot see "ENABLED" or "Jail". Two spellings of
	// one key also land on one field in map order. Only the exact names in the
	// schema are keys, at every depth.
	for _, k := range md.Keys() {
		if !cpKnownKeyPath(cpPolicyKeys, k) {
			return cpPolicy{}, fmt.Errorf("the cp policy has an unknown key %q", k.String())
		}
	}
	if err := p.validate(); err != nil {
		return cpPolicy{}, err
	}
	return p, nil
}

// cpKeyNode is one level of the policy's key schema. A table has fields, each
// an exact name; a map of tables takes any name at its level and continues into
// named; a leaf has neither. The daemon package may not use reflection, so the
// schema is written out, and a test ties it to the struct tags.
type cpKeyNode struct {
	fields map[string]*cpKeyNode
	named  *cpKeyNode
}

var (
	cpLeafKey    = &cpKeyNode{}
	cpCallerKeys = &cpKeyNode{fields: map[string]*cpKeyNode{
		"id": cpLeafKey, "directions": cpLeafKey, "put_prefixes": cpLeafKey, "get_prefixes": cpLeafKey,
		"replace": cpLeafKey,
	}}
	cpWorkspaceKeys = &cpKeyNode{fields: map[string]*cpKeyNode{
		"jail": cpLeafKey, "directions": cpLeafKey, "refuse_roots": cpLeafKey, "daily_bytes": cpLeafKey,
		// An array of tables: its elements' fields continue the same path.
		"callers": cpCallerKeys,
	}}
	cpPolicyKeys = &cpKeyNode{fields: map[string]*cpKeyNode{
		"enabled":    cpLeafKey,
		"workspaces": {named: cpWorkspaceKeys},
	}}
)

// cpKnownKeyPath reports whether a key path names fields of the schema by
// their exact names.
func cpKnownKeyPath(n *cpKeyNode, path []string) bool {
	for len(path) > 0 {
		switch {
		case n.fields != nil:
			child, ok := n.fields[path[0]]
			if !ok {
				return false
			}
			n, path = child, path[1:]
		case n.named != nil:
			n, path = n.named, path[1:]
		default:
			return false
		}
	}
	return true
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
