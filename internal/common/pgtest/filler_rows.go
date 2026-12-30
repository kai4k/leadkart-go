//go:build integration

package pgtest

import (
	"context"
	"crypto/md5" //nolint:gosec // names a test company the way the gates name it in SQL (md5), not a secret
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgtest/pgtestdb"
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
// The tables are analysed after, as the owner, and recorded as the test's own ([Analyze]). SeedTail fails the test when a table does not get Each rows per company.
func SeedTail(t testing.TB, owner *pgx.Conn, tail Tail, tables ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), ownerWorkLimit)
	defer cancel()
	like, err := uuid.Parse(tail.Like)
	if err != nil {
		t.Fatalf("pgtest.SeedTail: Like %q: %v", tail.Like, err)
		return
	}
	likeID := pgtype.UUID{Bytes: like, Valid: true}
	if err := queries(owner).ReplicaSession(ctx); err != nil {
		t.Fatalf("pgtest.SeedTail: %v", err)
		return
	}
	want := int64(tail.Each) * int64(tail.To-tail.From+1)
	for _, table := range tables {
		held, err := typed(owner, phName, quoteName(table)).CountCompanyRows(ctx, likeID)
		if err != nil || held < int64(tail.Each) {
			t.Fatalf("pgtest.SeedTail %s: company %s holds %d rows, the tail copies %d per company (%v)", table, tail.Like, held, tail.Each, err)
			return
		}
		cols, err := queries(owner).ListTailColumns(ctx, table)
		if err != nil {
			t.Fatalf("pgtest.SeedTail %s: %v", table, err)
			return
		}
		// company k takes the rows k * Each + g, g in [0, Each), of the company Like, modulo the rows it holds
		n, err := typed(owner, phName, quoteName(table), phColumns, cols.Columns, phValues, cols.Vals, phAll, "*").CopyTail(ctx, pgtestdb.CopyTailParams{
			Seed: tail.Seed, FromK: int32(tail.From), ToK: int32(tail.To), LikeCompany: likeID, Each: int32(tail.Each), Held: held, //nolint:gosec // a test's small counts
		})
		if err != nil {
			t.Fatalf("pgtest.SeedTail %s: %v", table, err)
			return
		}
		if n != want {
			t.Fatalf("pgtest.SeedTail %s: copied %d rows, want %d (%d per company)", table, n, want, tail.Each)
			return
		}
		Analyze(t, owner, table) // the tail's tables are this test's seed: the gate trusts their statistics
	}
}

// Company is the company md5(seed || k) as uuid text: the naming of a tail's companies, and of the
// companies most gates seed.
func Company(seed string, k int) string {
	return uuid.UUID(md5.Sum([]byte(seed + strconv.Itoa(k)))).String() //nolint:gosec // a test seed's name, not a secret
}
