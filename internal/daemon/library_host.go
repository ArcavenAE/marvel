package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/arcavenae/marvel/internal/buildversion"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/paths"
	"github.com/arcavenae/marvel/internal/session"
)

// libraryHost is what a library check reads on this host. It loads the client
// config at each read, so a changed root or accepted list needs no restart.
// The check calls it off the controller's lock.
type libraryHost struct{}

func (libraryHost) companies() (config.Companies, error) {
	cfg, err := config.Load()
	var path *fs.PathError
	if err != nil && !configLoadUsable(err) && !errors.As(err, &path) {
		// A parser's message can quote the file, and this one is kept in a
		// hold. A file half written fails the same way, so it is a read error.
		layout, lerr := paths.Default()
		if lerr != nil {
			return config.Companies{}, errors.New("the client config cannot be parsed")
		}
		return config.Companies{}, &fs.PathError{Op: "parse", Path: layout.Config(), Err: errors.New("the client config cannot be parsed")}
	}
	if !configLoadUsable(err) || cfg == nil {
		return config.Companies{}, errors.Join(errors.New("the client config cannot be read"), err)
	}
	return cfg.Companies, nil
}

func (h libraryHost) Roots() ([]string, error) {
	c, err := h.companies()
	if err != nil {
		return nil, fmt.Errorf("read company roots: %w", err)
	}
	return c.Roots, nil
}

func (h libraryHost) Accepted() ([]config.AcceptedLibrary, error) {
	c, err := h.companies()
	if err != nil {
		return nil, err
	}
	return c.Accepted, nil
}

// Checks is the host's list of programs a pre-flight may run and the longest
// limit a recipe may name, 5m when the config sets none.
func (h libraryHost) Checks() ([]config.AllowedCheck, time.Duration, error) {
	c, err := h.companies()
	if err != nil {
		return nil, 0, err
	}
	ceiling := 5 * time.Minute
	if c.CheckTimeoutMax != "" {
		// The text is not quoted: this reason is kept in a hold.
		d, perr := time.ParseDuration(c.CheckTimeoutMax)
		if perr != nil || d <= 0 {
			return nil, 0, errors.New("companies.check_timeout_max is not a positive duration")
		}
		ceiling = d
	}
	return c.Checks, ceiling, nil
}

// Tool and Var read the client config, which `marvel config tools set` and
// `marvel config vars set` write. A tool counts only as an absolute path.
func (h libraryHost) Tool(name string) (string, bool) {
	c, err := h.companies()
	path := c.Tools[name]
	return path, err == nil && filepath.IsAbs(path)
}

func (h libraryHost) Var(name string) (string, bool) {
	c, err := h.companies()
	v, ok := c.Vars[name]
	return v, err == nil && ok
}

func (h libraryHost) SpawnLog() (string, error) {
	c, err := h.companies()
	if err != nil {
		return "", err
	}
	return c.SpawnLog, nil
}

func (libraryHost) MarvelVersion() string { return buildversion.Version() }

// NewLibraryHost is what the daemon hands the session manager to read the
// host settings a library start needs.
func NewLibraryHost() session.LibraryHost { return libraryHost{} }
