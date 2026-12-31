package session

import (
	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/config"
)

// LibraryHost is what the host says about libraries.
type LibraryHost interface {
	company.Env
	Accepted() ([]config.AcceptedLibrary, error)
}
