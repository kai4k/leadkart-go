package contactupload

import "context"

// Repository persists uploads. The pgx implementation lives in the platform adapters.
type Repository interface {
	// Add persists a new upload.
	Add(ctx context.Context, u *Upload) error
	// UpdateByID loads the upload under its lock, applies updateFn and persists when it answers (true, nil); [ErrNotFound] when absent.
	UpdateByID(ctx context.Context, id ID, updateFn func(*Upload) (bool, error)) error
	// GetByID returns the upload or [ErrNotFound].
	GetByID(ctx context.Context, id ID) (*Upload, error)
}
