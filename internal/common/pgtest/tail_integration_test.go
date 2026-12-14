//go:build integration

// arch-test:no-timeout-needed — t.Context() against the package's own container, whose startup is bounded in RunMain.
// arch-test:raw-sql-justified — builds the template tables a tail copies, then reads the copy back: the copy is under test.

package pgtest_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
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
// kept, identity columns left to their defaults; its give-back takes exactly those rows back.
func TestSeedTail_CopiesTheTemplateSpreadAndRenamedPerCompany(t *testing.T) {
	t.Parallel()
	owner := ownerConn(t)
	ctx := t.Context()
	const table = "pgtest_tail.rows"
	for _, stmt := range []string{
		`CREATE SCHEMA IF NOT EXISTS pgtest_tail`,
		`CREATE TABLE ` + table + ` (
			seq       bigint GENERATED ALWAYS AS IDENTITY,
			id        uuid PRIMARY KEY,
			tenant_id uuid NOT NULL,
			parent_id uuid,
			name      text NOT NULL,
			note      text)`,
	} {
		if _, err := owner.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		// arch-test:context-background — drop after the test context is canceled
		_, _ = owner.Exec(context.Background(), `DROP SCHEMA pgtest_tail CASCADE`)
	})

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
		if _, err := owner.Exec(ctx, `INSERT INTO `+table+` (id, tenant_id, parent_id, name, note) VALUES ($1, $2, $3, $4, $5)`,
			r.id, like, parent, []string{"a", "b", "c"}[i], r.note); err != nil {
			t.Fatalf("template row %d: %v", i, err)
		}
	}

	tail := pgtest.Tail{Seed: "tt", From: 1, To: 4, Each: 2, Like: like}
	pgtest.SeedTail(t, owner, tail, table)

	// Company k takes the template's rows (k*2 + g) mod 3, g in {0, 1}, in their physical order.
	for k := tail.From; k <= tail.To; k++ {
		company := pgtest.Company(tail.Seed, k)
		got := readTailRows(t, owner, table, company)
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

	var total, outside int64
	if err := owner.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE tenant_id <> ALL($1::uuid[])) FROM `+table+` WHERE tenant_id <> $2`,
		companies(tail), like).Scan(&total, &outside); err != nil {
		t.Fatalf("count: %v", err)
	}
	if total != int64(tail.Each*(tail.To-tail.From+1)) || outside != 0 {
		t.Fatalf("tail rows %d (%d outside the tail's companies), want %d", total, outside, tail.Each*(tail.To-tail.From+1))
	}

	// The tail's Rows name exactly the rows SeedTail wrote.
	r := tail.Rows(table)
	tag, err := owner.Exec(ctx, `DELETE FROM `+r.Table+` WHERE `+r.Where, r.Args...)
	if err != nil {
		t.Fatalf("give back: %v", err)
	}
	if tag.RowsAffected() != total {
		t.Fatalf("Rows deleted %d rows, want the tail's %d", tag.RowsAffected(), total)
	}
}

func readTailRows(t *testing.T, owner *pgx.Conn, table, company string) []tailRow {
	t.Helper()
	rows, err := owner.Query(t.Context(), `SELECT id::text, tenant_id::text, parent_id::text, name, note, seq FROM `+table+` WHERE tenant_id = $1 ORDER BY seq`, company)
	if err != nil {
		t.Fatalf("read company %s: %v", company, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[tailRow])
	if err != nil {
		t.Fatalf("read company %s: %v", company, err)
	}
	return got
}

// tailName is the tail's name of the uuid value in company k, computed by the database.
func tailName(t *testing.T, owner *pgx.Conn, seed string, k int, value string) string {
	t.Helper()
	var name string
	if err := owner.QueryRow(t.Context(), `SELECT md5($1::text || $2::int || '-' || $3::uuid::text)::uuid::text`, seed, k, value).Scan(&name); err != nil {
		t.Fatalf("tail name: %v", err)
	}
	return name
}

func companies(tail pgtest.Tail) []string {
	out := make([]string, 0, tail.To-tail.From+1)
	for k := tail.From; k <= tail.To; k++ {
		out = append(out, pgtest.Company(tail.Seed, k))
	}
	return out
}
