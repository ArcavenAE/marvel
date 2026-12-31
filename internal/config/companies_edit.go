package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"slices"

	"gopkg.in/yaml.v3"
)

// CompaniesEdit is a change to the companies block of the config file. It
// works on the file's own YAML, so every other setting and comment stays.
type CompaniesEdit struct {
	// Now is the block as the file held it before this edit.
	Now   Companies
	block *yaml.Node
	// asked applies each change to the decoded file, to compare with what the
	// edited file decodes to.
	asked []func(companies map[string]any)
}

// EditCompanies runs edit on the companies block and writes the file whole.
// It holds the config lock from the read to the write, as Update does, so two
// changes at once do not lose one. An edit that returns an error, or changes
// nothing, leaves the file alone, and so does a file that cannot be read as a
// config.
func EditCompanies(edit func(*CompaniesEdit) error) error {
	path, err := configPath()
	if err != nil {
		return err
	}
	target, unlock, err := lockConfig(path)
	if err != nil {
		return err
	}
	defer unlock()

	data, err := os.ReadFile(target)
	if errors.Is(err, fs.ErrNotExist) {
		data, err = yaml.Marshal(defaultConfig())
	}
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	cfg, doc, err := parseForEdit(data)
	if err != nil {
		return fmt.Errorf("%s is left as it was: %w", path, err)
	}
	block, err := mappingAt(doc.Content[0], "companies")
	if err != nil {
		return fmt.Errorf("%s is left as it was: %w", path, err)
	}
	e := &CompaniesEdit{Now: cfg.Companies, block: block}
	if err := edit(e); err != nil {
		return err
	}
	if len(e.asked) == 0 {
		return nil
	}

	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(4)
	if err := errors.Join(enc.Encode(doc), enc.Close()); err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	if _, _, err := parseForEdit(out.Bytes()); err != nil {
		return fmt.Errorf("%s is left as it was: the edit would not read back: %w", path, err)
	}
	if err := onlyAsked(data, out.Bytes(), e.asked); err != nil {
		return fmt.Errorf("%s is left as it was: %w", path, err)
	}
	return writeTarget(target, out.Bytes())
}

// onlyAsked reports an error unless after decodes to what before decodes to
// with the asked changes made, and nothing else different.
func onlyAsked(before, after []byte, asked []func(map[string]any)) error {
	var want, got map[string]any
	if err := errors.Join(yaml.Unmarshal(before, &want), yaml.Unmarshal(after, &got)); err != nil {
		return err
	}
	if want == nil {
		want = map[string]any{}
	}
	companies := childMap(want, "companies")
	for _, change := range asked {
		change(companies)
	}
	dropEmptyLists(companies)
	dropEmptyLists(childMap(got, "companies"))
	if !reflect.DeepEqual(want, got) {
		return errors.New("the edit would change more than was asked")
	}
	return nil
}

// dropEmptyLists makes an empty list and an absent one the same.
func dropEmptyLists(m map[string]any) {
	for k, v := range m {
		if list, ok := v.([]any); ok && len(list) == 0 {
			delete(m, k)
		}
	}
}

// entryAt is the position of the i-th entry of a list, or -1. An empty line is
// an item of the file's list and not of the decoded one, so it is not counted.
func entryAt(n, i int, empty func(int) bool) int {
	for at := range n {
		if empty(at) {
			continue
		}
		if i == 0 {
			return at
		}
		i--
	}
	return -1
}

func emptyItem(n *yaml.Node) bool {
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// childMap returns the mapping at key in m, adding one when there is none.
func childMap(m map[string]any, key string) map[string]any {
	c, _ := m[key].(map[string]any)
	if c == nil {
		c = map[string]any{}
		m[key] = c
	}
	return c
}

// suppliedByMerge reports whether a `<<` merge in m supplies key, which m does
// not write itself. Writing it beside the merge would replace what the merge
// gives.
func suppliedByMerge(m *yaml.Node, key string) bool {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Tag == "!!merge" && holdsMergeKey(m.Content[i+1], key) {
			return true
		}
	}
	return false
}

func holdsMergeKey(v *yaml.Node, key string) bool {
	switch v.Kind {
	case yaml.AliasNode:
		return holdsMergeKey(v.Alias, key)
	case yaml.MappingNode:
		return valueAt(v, key) != nil || suppliedByMerge(v, key)
	case yaml.SequenceNode:
		for _, item := range v.Content {
			if holdsMergeKey(item, key) {
				return true
			}
		}
	}
	return false
}

func mergeRefusal(key string) error {
	return fmt.Errorf("%s comes from a YAML merge (<<), so writing it here would replace it; it is not changed", key)
}

// parseForEdit reads data both as a config and as YAML nodes. It refuses a
// second document, which a rewrite would drop.
func parseForEdit(data []byte) (*Config, *yaml.Node, error) {
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, nil, fmt.Errorf("parse config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	doc := &yaml.Node{}
	if err := dec.Decode(doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, fmt.Errorf("parse config: %w", err)
	}
	if err := dec.Decode(&yaml.Node{}); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("the file holds more than one YAML document")
	}
	if len(doc.Content) == 0 && len(bytes.TrimSpace(data)) > 0 {
		return nil, nil, errors.New("the file holds comments and no settings, and a rewrite would drop them")
	}
	if len(doc.Content) == 0 {
		doc = &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	return &cfg, doc, nil
}

// valueAt is the value of key in the mapping m, or nil.
func valueAt(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// nodeAt returns the value of key in m as a node of kind, adding it when it is
// absent and filling it in when it has no value.
func nodeAt(m *yaml.Node, key string, kind yaml.Kind) (*yaml.Node, error) {
	v := valueAt(m, key)
	if v == nil {
		if suppliedByMerge(m, key) {
			return nil, mergeRefusal(key)
		}
		v = &yaml.Node{Kind: kind}
		k := &yaml.Node{}
		k.SetString(key)
		m.Content = append(m.Content, k, v)
	}
	if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
		v.Kind, v.Tag, v.Value, v.Style = kind, "", "", 0
	}
	if err := unanchored(key, v); err != nil {
		return nil, err
	}
	if v.Kind != kind {
		return nil, fmt.Errorf("%s is not written as a plain block, so it is not edited", key)
	}
	// `{}` and `[]` grow as blocks.
	if len(v.Content) == 0 {
		v.Style = 0
	}
	return v, nil
}

// unanchored refuses a value that carries a YAML anchor: changing it would
// change every alias of it too.
func unanchored(key string, v *yaml.Node) error {
	if v.Anchor != "" {
		return fmt.Errorf("%s carries the anchor &%s, which other settings may use, so it is not changed", key, v.Anchor)
	}
	return nil
}

func mappingAt(m *yaml.Node, key string) (*yaml.Node, error) {
	if m.Kind != yaml.MappingNode {
		return nil, errors.New("the config is not a mapping")
	}
	block, err := nodeAt(m, key, yaml.MappingNode)
	if err != nil {
		return nil, err
	}
	return block, textKeys(block, key)
}

// textKeys refuses a mapping with a key that is not text: the edit could not be
// compared with what was asked.
func textKeys(m *yaml.Node, name string) error {
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := m.Content[i]
		for k.Kind == yaml.AliasNode {
			k = k.Alias
		}
		if tag := k.ShortTag(); tag != "!!str" && tag != "!!merge" {
			return fmt.Errorf("%s holds a key that is not text, so it is not changed; quote the key %q", name, k.Value)
		}
	}
	return nil
}

func text(s string) *yaml.Node {
	n := &yaml.Node{}
	n.SetString(s)
	return n
}

func put(m *yaml.Node, key, value string) error {
	if v := valueAt(m, key); v != nil {
		if err := unanchored(key, v); err != nil {
			return err
		}
		v.Kind, v.Content, v.Alias = yaml.ScalarNode, nil, nil
		v.SetString(value)
		return nil
	}
	if suppliedByMerge(m, key) {
		return mergeRefusal(key)
	}
	m.Content = append(m.Content, text(key), text(value))
	return nil
}

// SetTool names the program a recipe asks for as tool:<name>.
func (e *CompaniesEdit) SetTool(name, path string) error { return e.setIn("tools", name, path) }

// SetVar sets the value behind {var:<name>}.
func (e *CompaniesEdit) SetVar(name, value string) error { return e.setIn("vars", name, value) }

func (e *CompaniesEdit) setIn(key, name, value string) error {
	m, err := nodeAt(e.block, key, yaml.MappingNode)
	if err != nil {
		return err
	}
	if err := textKeys(m, "companies."+key); err != nil {
		return err
	}
	if err := put(m, name, value); err != nil {
		return err
	}
	e.asked = append(e.asked, func(c map[string]any) { childMap(c, key)[name] = value })
	return nil
}

// SetSpawnLog sets the file a launch from a definition appends its line to.
func (e *CompaniesEdit) SetSpawnLog(path string) error {
	if err := put(e.block, "spawn_log", path); err != nil {
		return err
	}
	e.asked = append(e.asked, func(c map[string]any) { c["spawn_log"] = path })
	return nil
}

// AddRoot adds a library folder.
func (e *CompaniesEdit) AddRoot(path string) error {
	return e.appendTo("roots", text(path), path)
}

// Accept adds one entry to the accepted list.
func (e *CompaniesEdit) Accept(lib AcceptedLibrary) error {
	entry := &yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle}
	entry.Content = []*yaml.Node{
		text("name"), text(lib.Name),
		text("version"), text(lib.Version),
		text("hash"), text(lib.Hash),
	}
	return e.appendTo("accepted", entry, map[string]any{"name": lib.Name, "version": lib.Version, "hash": lib.Hash})
}

func (e *CompaniesEdit) appendTo(key string, n *yaml.Node, decoded any) error {
	seq, err := nodeAt(e.block, key, yaml.SequenceNode)
	if err != nil {
		return err
	}
	seq.Content = append(seq.Content, n)
	e.asked = append(e.asked, func(c map[string]any) {
		list, _ := c[key].([]any)
		c[key] = append(slices.Clone(list), decoded)
	})
	return nil
}

// RemoveRoot and Drop take out the entry at index i of Now.Roots and
// Now.Accepted.
func (e *CompaniesEdit) RemoveRoot(i int) error { return e.removeFrom("roots", i) }

// Drop removes one accepted entry.
func (e *CompaniesEdit) Drop(i int) error { return e.removeFrom("accepted", i) }

func (e *CompaniesEdit) removeFrom(key string, i int) error {
	seq, err := nodeAt(e.block, key, yaml.SequenceNode)
	if err != nil {
		return err
	}
	at := -1
	if i >= 0 {
		at = entryAt(len(seq.Content), i, func(j int) bool { return emptyItem(seq.Content[j]) })
	}
	if at < 0 {
		return fmt.Errorf("%s has no entry %d", key, i)
	}
	seq.Content = append(seq.Content[:at], seq.Content[at+1:]...)
	e.asked = append(e.asked, func(c map[string]any) {
		list, _ := c[key].([]any)
		if at := entryAt(len(list), i, func(j int) bool { return list[j] == nil }); at >= 0 {
			c[key] = slices.Delete(slices.Clone(list), at, at+1)
		}
	})
	return nil
}
