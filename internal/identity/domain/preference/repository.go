package preference

import (
	"context"
	"errors"
)

// ErrNotFound is returned when the person has saved no preferences yet.
var ErrNotFound = errors.New("preference: not found")

// ErrAlreadyExists is returned by [Repository.Add] when the person already has a row
// (a concurrent first save); the caller then updates it.
var ErrAlreadyExists = errors.New("preference: already exists")

// Repository persists [Preferences]. A person's rows are never deleted.
type Repository interface {
	// Add stores a person's first saved look, or [ErrAlreadyExists].
	Add(ctx context.Context, p *Preferences) error

	// GetByPersonID returns the saved look or [ErrNotFound].
	GetByPersonID(ctx context.Context, id PersonID) (*Preferences, error)

	// UpdateByID locks the person's row, runs mutator on it and persists: (true, nil)
	// persists, (false, nil) is a no-op, an error rolls back. [ErrNotFound] when none.
	UpdateByID(ctx context.Context, id PersonID, mutator func(*Preferences) (bool, error)) error
}
