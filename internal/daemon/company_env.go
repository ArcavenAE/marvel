package daemon

import (
	"fmt"

	"github.com/arcavenae/marvel/internal/buildversion"
	"github.com/arcavenae/marvel/internal/config"
)

// companyEnv is the company.Env a launch reads. It reads companies.roots from
// the client config at each launch, so a changed root applies to the next one
// with no restart (docs/design/companies.md, "Stores and roots"). No tool or
// var is configurable yet, so those report nothing.
type companyEnv struct{}

func (companyEnv) Roots() ([]string, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return cfg.CompanyRoots(), nil
}

func (companyEnv) Tool(string) (string, bool) { return "", false }
func (companyEnv) Var(string) (string, bool)  { return "", false }
func (companyEnv) MarvelVersion() string      { return buildversion.Version() }
