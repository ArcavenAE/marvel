package daemon

import (
	"errors"
	"fmt"

	"github.com/arcavenae/marvel/internal/buildversion"
	"github.com/arcavenae/marvel/internal/config"
)

// libraryHost is what a library check reads on this host. It loads the client
// config at each read, so a changed root or accepted list needs no restart.
// The check calls it off the controller's lock.
type libraryHost struct{}

func (libraryHost) companies() (config.Companies, error) {
	cfg, err := config.Load()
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

// Tool and Var report nothing: no command sets either yet.
func (libraryHost) Tool(string) (string, bool) { return "", false }
func (libraryHost) Var(string) (string, bool)  { return "", false }

func (libraryHost) MarvelVersion() string { return buildversion.Version() }
