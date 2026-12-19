package printdoc

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

var (
	// ErrSourceNotFound means the company has no such document, or the caller's scope does not reach it.
	ErrSourceNotFound = errors.New("documents: source not found")
	// ErrSourceNotReady means the document exists but is not in a state that is printed.
	ErrSourceNotReady = errors.New("documents: source not ready")
	// ErrRendererUnavailable means the renderer could not be reached, took too long or failed on its side.
	ErrRendererUnavailable = errors.New("documents: the renderer is unavailable")
)

// Params narrows a document that covers a period; both are "2006-01-02" or empty.
type Params struct{ From, To string }

// Key tells two periods of one document apart; "" when none was asked for.
func (p Params) Key() string {
	if p.From == "" && p.To == "" {
		return ""
	}
	return p.From + ".." + p.To
}

// LoadQuery asks for one business document as the caller may see it.
type LoadQuery struct {
	TenantID tenant.ID
	SourceID string
	Scope    leadscope.Scope
	Params   Params
}

// Document is what one business document prints.
type Document interface {
	Meta() Meta
	Data() Picturer
}

// Loader reads the documents of one kind (ErrSourceNotFound, ErrSourceNotReady). ErrSourceNotReady is
// answered only for a document the query's scope reaches.
type Loader interface {
	Load(ctx context.Context, q LoadQuery) (Document, error)
}

// Loaders is the loader of each kind, bound by the composition root.
type Loaders map[kind.Slug]Loader

// Reach reports whether the caller's scope reaches the document, printable now or not:
// ErrSourceNotFound when it does not, kind.ErrUnknown for a kind with no loader.
func (l Loaders) Reach(ctx context.Context, k kind.Slug, q LoadQuery) error {
	loader, ok := l[k]
	if !ok {
		return fmt.Errorf("%w: %s has no loader", kind.ErrUnknown, string(k))
	}
	if _, err := loader.Load(ctx, q); err != nil && !errors.Is(err, ErrSourceNotReady) {
		return fmt.Errorf("load %s: %w", k, err)
	}
	return nil
}

// LabelReader answers the copies a company prints of a kind whose labels it may set; none means one
// unlabelled copy.
type LabelReader interface {
	CopyLabels(ctx context.Context, tenantID tenant.ID, k kind.Slug) ([]string, error)
}
