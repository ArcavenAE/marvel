package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"gopkg.in/yaml.v3"
)

// CompaniesEdit is a change to the companies block of the config file. It
// works on the file's own YAML, so every other setting and comment stays.
type CompaniesEdit struct {
	// Now is the block as the file held it before this edit.
	Now     Companies
	block   *yaml.Node
	changed bool
}

// EditCompanies runs edit on the companies block and writes the file whole.
// It holds a lock on config.yaml.lock from the read to the write, so two edits
// at once do not lose one. Save's other callers do not take that lock. An edit
// that returns an error, or changes nothing, leaves the file alone, and so
// does a file that cannot be read as a config.
func EditCompanies(edit func(*CompaniesEdit) error) error {
	path, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	// Closing releases the lock. The file stays: removing it would let two
	// writers lock two files.
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock %s: %w", lock.Name(), err)
	}

	data, err := os.ReadFile(path)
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
	if !e.changed {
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
	return writeWhole(path, out.Bytes())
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
	return nodeAt(m, key, yaml.MappingNode)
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
	if err := put(m, name, value); err != nil {
		return err
	}
	e.changed = true
	return nil
}

// SetSpawnLog sets the file a launch from a definition appends its line to.
func (e *CompaniesEdit) SetSpawnLog(path string) error {
	if err := put(e.block, "spawn_log", path); err != nil {
		return err
	}
	e.changed = true
	return nil
}

// AddRoot adds a library folder.
func (e *CompaniesEdit) AddRoot(path string) error {
	return e.appendTo("roots", text(path))
}

// Accept adds one entry to the accepted list.
func (e *CompaniesEdit) Accept(lib AcceptedLibrary) error {
	entry := &yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle}
	entry.Content = []*yaml.Node{
		text("name"), text(lib.Name),
		text("version"), text(lib.Version),
		text("hash"), text(lib.Hash),
	}
	return e.appendTo("accepted", entry)
}

func (e *CompaniesEdit) appendTo(key string, n *yaml.Node) error {
	seq, err := nodeAt(e.block, key, yaml.SequenceNode)
	if err != nil {
		return err
	}
	seq.Content = append(seq.Content, n)
	e.changed = true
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
	if i < 0 || i >= len(seq.Content) {
		return fmt.Errorf("%s has no entry %d", key, i)
	}
	seq.Content = append(seq.Content[:i], seq.Content[i+1:]...)
	e.changed = true
	return nil
}
