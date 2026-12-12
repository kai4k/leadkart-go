package adapters

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
)

// originColumns is the import_id and source_key column values of a record's origin: both NULL for a
// record made by hand (the table's CHECK keeps the two together).
func originColumns(o bulkimport.Origin, ok bool) (pgtype.UUID, *string) {
	if !ok {
		return pgtype.UUID{}, nil
	}
	return pgconv.PgUUID(o.ImportID), &o.SourceKey
}

// originFromColumns is the origin the import_id and source_key columns hold (zero for NULL).
func originFromColumns(importID pgtype.UUID, key *string) bulkimport.Origin {
	if !importID.Valid || key == nil {
		return bulkimport.Origin{}
	}
	return bulkimport.Origin{ImportID: pgconv.UUIDFromPg(importID), SourceKey: *key}
}

// isUniqueViolationOn reports whether err is a unique violation of the named constraint or index.
func isUniqueViolationOn(err error, constraint string) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == constraint
}
