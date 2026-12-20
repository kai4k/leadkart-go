//go:build integration

// arch-test:raw-sql-reason — generates a tenant tail by copying rows inside Postgres, in one set-based statement. The generation
//   is the point, and no typed query writes at that size and shape.

package pgtest

import (
	"context"
	"crypto/md5" //nolint:gosec // names a test company the way the gates name it in SQL (md5), not a secret
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Tail is the long tail of small companies a plan gate plans beside: companies md5(Seed || k) for k in
// [From, To], each holding Each rows of every table [SeedTail] fills, copied from the company Like.
//
// A SaaS table holds such a tail, and it is what flips a company-led read: the planner prices
// "tenant_id = <a parameter or an outer column>" at 1 / n_distinct(tenant_id) of the table, far below
// a real company's rows, so under a generic plan a company-led index looks as cheap as a key (lanes PP
// and HS). A gate seeded with a few big companies plans on statistics no production table has.
type Tail struct {
	Seed     string
	From, To int
	Each     int
	Like     string
}

// Rows are the tail's rows of table, for the gate's one give-back.
func (tl Tail) Rows(table string) Rows {
	return Rows{
		Table: table,
		Where: `tenant_id IN (SELECT md5($1::text || k)::uuid FROM generate_series($2::int, $3::int) k)`,
		Args:  []any{tl.Seed, tl.From, tl.To},
	}
}

// SeedTail fills each table, through the schema owner's connection, with the tail: for every company of
// the tail, a copy of tail.Each rows of the company tail.Like, which the gate has already seeded:
// company k copies Like's rows k * Each .. k * Each + Each - 1 (by physical order, modulo the rows Like
// holds), so the tail's values are spread like the company's, never one row repeated into a hot value
// (a phone every tail company shared skewed the phone's statistics a gate planned on). NULLs stay NULL.
//
// Every uuid column but tenant_id is renamed per company, md5(Seed || k || '-' || value): the renamed
// keys are unique per company and consistent within a row, so a copied row keys its own lead, product
// or member. Each table is copied by its own row order, so across tables a renamed reference meets a
// copied row only when the row it names was copied into the same company; most child rows of a tail
// dangle. A gate that needs joined statistics (children per parent) copies the children of the copied
// parents itself. tenant_id becomes the tail company. Identity, serial and generated columns take
// their defaults.
//
// Foreign keys and triggers are off for the session (session_replication_role = replica): the rows are
// the statistics, not the graph. That is a session setting, so owner is one connection, never a pool.
// The tables are analysed after, as the owner, and recorded as the test's own ([Analyze]). The gate's give-back takes the rows back through
// [Tail.Rows]; SeedTail fails the test when a table does not get Each rows per company.
func SeedTail(t testing.TB, owner *pgx.Conn, tail Tail, tables ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), ownerWorkLimit)
	defer cancel()
	if _, err := owner.Exec(ctx, `SET session_replication_role = replica`); err != nil {
		t.Fatalf("pgtest.SeedTail: %v", err)
		return
	}
	want := int64(tail.Each) * int64(tail.To-tail.From+1)
	for _, table := range tables {
		var held int64
		if err := owner.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE tenant_id = $1::uuid`, tail.Like).Scan(&held); err != nil || held < int64(tail.Each) {
			t.Fatalf("pgtest.SeedTail %s: company %s holds %d rows, the tail copies %d per company (%v)", table, tail.Like, held, tail.Each, err)
			return
		}
		cols, err := tailColumns(ctx, owner, table)
		if err != nil {
			t.Fatalf("pgtest.SeedTail %s: %v", table, err)
			return
		}
		stmt := tailInsert(table, cols)
		tag, err := owner.Exec(ctx, stmt, tail.Seed, tail.From, tail.To, tail.Like, tail.Each, held)
		if err != nil {
			t.Fatalf("pgtest.SeedTail %s: %v\n%s", table, err, stmt)
			return
		}
		if tag.RowsAffected() != want {
			t.Fatalf("pgtest.SeedTail %s: copied %d rows, want %d (%d per company)", table, tag.RowsAffected(), want, tail.Each)
			return
		}
		Analyze(t, owner, table) // the tail's tables are this test's seed: the gate trusts their statistics
	}
}

// tailColumn is a column a tail copy writes.
type tailColumn struct {
	name string
	uuid bool
}

// tailColumns reads from the catalogue the columns of table a copy writes: every live column but the
// identity, serial and generated ones.
func tailColumns(ctx context.Context, q Querier, table string) ([]tailColumn, error) {
	rows, err := q.Query(ctx, `
		SELECT a.attname, a.atttypid = 'uuid'::regtype
		FROM   pg_attribute a
		LEFT   JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		WHERE  a.attrelid = $1::regclass AND a.attnum > 0 AND NOT a.attisdropped
		AND    a.attgenerated = '' AND a.attidentity = ''
		AND    coalesce(pg_get_expr(d.adbin, d.adrelid), '') NOT LIKE 'nextval(%'
		ORDER  BY a.attnum`, table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (tailColumn, error) {
		var c tailColumn
		err := row.Scan(&c.name, &c.uuid)
		return c, err
	})
}

// tailInsert is the copy of the company $4's rows of table ($6 of them) into every company md5($1 || k),
// k in [$2, $3], $5 each: company k takes rows k * $5 + g, g in [0, $5), modulo $6.
func tailInsert(table string, cols []tailColumn) string {
	names := make([]string, 0, len(cols))
	values := make([]string, 0, len(cols))
	for _, c := range cols {
		col := pgx.Identifier{c.name}.Sanitize()
		names = append(names, col)
		switch {
		case c.name == "tenant_id":
			values = append(values, `md5($1::text || k)::uuid`)
		case c.uuid:
			values = append(values, `md5($1::text || k || '-' || s.`+col+`::text)::uuid`)
		default:
			values = append(values, `s.`+col)
		}
	}
	return `INSERT INTO ` + table + ` (` + strings.Join(names, ", ") + `)
		SELECT ` + strings.Join(values, ", ") + `
		FROM generate_series($2::int, $3::int) k CROSS JOIN generate_series(0, $5::int - 1) g
		JOIN (SELECT *, row_number() OVER (ORDER BY ctid) - 1 AS tail_row FROM ` + table + ` WHERE tenant_id = $4::uuid) s
		  ON s.tail_row = (k::bigint * $5 + g) % $6::bigint`
}

// Company is the company md5(seed || k) as uuid text: the naming of a tail's companies, and of the
// companies most gates seed.
func Company(seed string, k int) string {
	return uuid.UUID(md5.Sum([]byte(seed + strconv.Itoa(k)))).String() //nolint:gosec // a test seed's name, not a secret
}
