//go:build integration

package pgtest

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/leadkart/leadkart-go/internal/common/pgtest/pgtestdb"
)

// The statements in sql/*.sql are static sqlc queries; the few that name a database, role or table that only exists at run time carry an
// lk_ph_* placeholder where the name goes. [typed] binds each placeholder to a pgx-quoted identifier or literal at the driver, so no SQL text
// is composed in Go: the statement is the sqlc one, the name is quoted by pgx.

const (
	phName     = "lk_ph_name"
	phBase     = "lk_ph_base"
	phComment  = "'lk_ph_comment'"
	phPassword = "'lk_ph_password'"
	phColumns  = "lk_ph_columns"
	phValues   = "lk_ph_values"
	phAll      = "lk_ph_all" // the select-all of the table, which sqlc would otherwise expand to the stand-in columns
)

// quoteName is a (possibly schema-qualified) relation name quoted as an identifier.
func quoteName(name string) string { return pgx.Identifier(strings.Split(name, ".")).Sanitize() }

// quoteLiteral is s as a quoted string literal.
func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// swapDB rewrites the placeholders of every statement that goes through it.
type swapDB struct {
	db    pgtestdb.DBTX
	r     *strings.Replacer
	extra []any // arguments of the statement that takes the place of lk_statement, after the query's own
}

func (s swapDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return s.db.Exec(ctx, s.r.Replace(sql), append(args, s.extra...)...)
}

func (s swapDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return s.db.Query(ctx, s.r.Replace(sql), append(args, s.extra...)...)
}

func (s swapDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return s.db.QueryRow(ctx, s.r.Replace(sql), append(args, s.extra...)...)
}

// typed is the sqlc queries over db with each placeholder (old, new pairs) swapped for its value.
func typed(db pgtestdb.DBTX, pairs ...string) *pgtestdb.Queries {
	return pgtestdb.New(swapDB{db: db, r: strings.NewReplacer(pairs...)})
}

// queries is the sqlc queries over db, for the statements that name nothing at run time.
func queries(db pgtestdb.DBTX) *pgtestdb.Queries { return pgtestdb.New(db) }

// typedOver is [typed] for a query that wraps a statement under test: extra are that statement's arguments.
func typedOver(db pgtestdb.DBTX, extra []any, pairs ...string) *pgtestdb.Queries {
	return pgtestdb.New(swapDB{db: db, r: strings.NewReplacer(pairs...), extra: extra})
}
