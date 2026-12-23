// Package freehand implements the parse layer for freehand's --json stream.
package freehand

import (
	"context"
	"io"

	"github.com/arcavenae/marvel/internal/runtime/events"
)

// Parser is a stub: it emits nothing yet.
type Parser struct{}

// Parse is a stub.
func (p *Parser) Parse(context.Context, io.Reader, func(events.Event)) error { return nil }

// SessionPath is a stub.
func (p *Parser) SessionPath() string { return "" }
