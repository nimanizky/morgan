package port

import (
	"context"

	"github.com/nimanizky/morgan/internal/core/domain"
)

// Fetcher pulls new messages from somewhere (Gmail, a folder of .eml files).
type Fetcher interface {
	Fetch(ctx context.Context) ([]domain.Message, error)
	// MarkProcessed is called after a message is stored, so the source can
	// label/move it. Implementations may no-op.
	MarkProcessed(ctx context.Context, m domain.Message) error
}

// Parser understands the emails of one sender.
type Parser interface {
	Name() string
	Match(m domain.Message) bool
	Parse(m domain.Message) (domain.Parsed, error)
}
