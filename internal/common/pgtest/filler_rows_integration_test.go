//go:build integration

// arch-test:no-timeout-needed — t.Context() against the package's own container, whose startup is bounded in RunMain.

package pgtest_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest/pgtestdb"
)

// tailRow is one row of the template table, read back by its company.
type tailRow struct {
	ID, TenantID, ParentID string
	Name                   string
	Note                   *string
	Seq                    int64
}

// The tail copies the template company's rows into every tail company: Each rows per company, taken in
// turn over the template (never one row repeated), every uuid but tenant_id renamed per company, NULLs
// kept, identity columns left to their defaults.
func TestSeedTail_CopiesTheTemplateSpreadAndRenamedPerCompany(t *testing.T) {
	t.Parallel()
	owner := ownerConn(t)
	ctx := t.Context()
	const table = "pgtest_tail.rows"
	runFixture(t, owner, "tail_rows")
	runFixtureAfter(t, owner, "tail_drop")
	q := pgtestdb.New(owner)

	like := pgtest.Company("tt-like", 0)
	parent := pgtest.Company("tt-parent", 0)
	template := []struct {
		id   string
		note *string
	}{
		{pgtest.Company("tt-row", 0), new("first")},
		{pgtest.Company("tt-row", 1), nil},
		{pgtest.Company("tt-row", 2), new("third")},
	}
	for i, r := range template {
		if err := q.InsertTailTemplateRow(ctx, pgtestdb.InsertTailTemplateRowParams{
			ID: tailUUID(r.id), TenantID: tailUUID(like), ParentID: tailUUID(parent), Name: []string{"a", "b", "c"}[i], Note: r.note,
		}); err != nil {
			t.Fatalf("template row %d: %v", i, err)
		}
	}

	tail := pgtest.Tail{Seed: "tt", From: 1, To: 4, Each: 2, Like: like}
	pgtest.SeedTail(t, owner, tail, table)

	// Company k takes the template's rows (k*2 + g) mod 3, g in {0, 1}, in their physical order.
	for k := tail.From; k <= tail.To; k++ {
		company := pgtest.Company(tail.Seed, k)
		got := readTailRows(t, owner, company)
		if len(got) != tail.Each {
			t.Fatalf("company %d holds %d rows, want %d", k, len(got), tail.Each)
		}
		wantSrc := map[string]int{} // the renamed id of each template row company k copies -> that row
		for g := range tail.Each {
			src := (k*tail.Each + g) % len(template)
			wantSrc[tailName(t, owner, tail.Seed, k, template[src].id)] = src
		}
		for g, row := range got {
			src, ok := wantSrc[row.ID]
			if !ok {
				t.Errorf("company %d row %d: id %s is no template row of its turn renamed md5(seed || k || '-' || id) (want one of %v)", k, g, row.ID, wantSrc)
				continue
			}
			delete(wantSrc, row.ID)
			from := template[src]
			if want := tailName(t, owner, tail.Seed, k, parent); row.ParentID != want {
				t.Errorf("company %d row %d: parent %s, want %s", k, g, row.ParentID, want)
			}
			if want := []string{"a", "b", "c"}[src]; row.Name != want {
				t.Errorf("company %d row %d: name %q, want the template's row %d (%q)", k, g, row.Name, src, want)
			}
			if (row.Note == nil) != (from.note == nil) || (row.Note != nil && *row.Note != *from.note) {
				t.Errorf("company %d row %d: note %v, want the template's %v", k, g, row.Note, from.note)
			}
			if row.Seq <= int64(len(template)) {
				t.Errorf("company %d row %d: identity %d copied, want a fresh default", k, g, row.Seq)
			}
		}
	}

	count, err := q.CountTailRows(ctx, pgtestdb.CountTailRowsParams{Companies: tailUUIDs(companies(tail)), TemplateCompany: tailUUID(like)})
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	total, outside := count.Total, count.Outside
	if total != int64(tail.Each*(tail.To-tail.From+1)) || outside != 0 {
		t.Fatalf("tail rows %d (%d outside the tail's companies), want %d", total, outside, tail.Each*(tail.To-tail.From+1))
	}
}

func readTailRows(t *testing.T, owner *pgx.Conn, company string) []tailRow {
	t.Helper()
	rows, err := pgtestdb.New(owner).ListTailRows(t.Context(), tailUUID(company))
	if err != nil {
		t.Fatalf("read company %s: %v", company, err)
	}
	got := make([]tailRow, 0, len(rows))
	for _, r := range rows {
		got = append(got, tailRow{ID: r.ID, TenantID: r.TenantID, ParentID: r.ParentID, Name: r.Name, Note: r.Note, Seq: *r.Seq})
	}
	return got
}

// tailName is the tail's name of the uuid value in company k, computed by the database.
func tailName(t *testing.T, owner *pgx.Conn, seed string, k int, value string) string {
	t.Helper()
	name, err := pgtestdb.New(owner).TailName(t.Context(), pgtestdb.TailNameParams{Seed: seed, K: int32(k), Value: tailUUID(value)})
	if err != nil {
		t.Fatalf("tail name: %v", err)
	}
	return name
}

func tailUUID(s string) pgtype.UUID { return pgtype.UUID{Bytes: uuid.MustParse(s), Valid: true} }

func tailUUIDs(ss []string) []pgtype.UUID {
	out := make([]pgtype.UUID, len(ss))
	for i, s := range ss {
		out[i] = tailUUID(s)
	}
	return out
}

func companies(tail pgtest.Tail) []string {
	out := make([]string, 0, tail.To-tail.From+1)
	for k := tail.From; k <= tail.To; k++ {
		out = append(out, pgtest.Company(tail.Seed, k))
	}
	return out
}
