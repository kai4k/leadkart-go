package donotcontact

import "context"

// Repository persists the register. Pgx implementation in adapters/.
type Repository interface {
	// GetByID answers the number's entry as it stands: off at version 0 when it was never marked. It does not lock.
	GetByID(ctx context.Context, id ID) (*Number, error)

	// UpdateByID takes the number's lock (the one every writer of the number takes, see unverifiedcontact.MobileClaimer),
	// loads the entry (a fresh one for a number never marked), runs updateFn, then persists it and drains its events in the
	// same transaction. updateFn: (true, nil) commits; (false, nil) aborts cleanly; (_, err) rolls back.
	UpdateByID(ctx context.Context, id ID, updateFn func(*Number) (bool, error)) error
}
