//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — moves a lead's or reminder's owner between two reads of one page, which only a
// concurrent writer does; the commands that change owners are tested elsewhere.

package adapters_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// moveTracer runs move once, right after the first statement of a page read that touches table has finished: the
// writer that lands between two of the page's statements. A reader that opened one snapshot never sees it.
type moveTracer struct {
	table   string
	move    func()
	seen    atomic.Int32
	pending atomic.Bool
}

func (m *moveTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, m.table) && !strings.Contains(d.SQL, "set_config") {
		m.pending.Store(true)
	}
	return ctx
}

func (m *moveTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
	if m.pending.Swap(false) && m.seen.Add(1) == 1 {
		m.move()
	}
}

// tracedPool is a second pool on the same database whose connections report to tr.
func tracedPool(t *testing.T, base *pgxpool.Pool, tr pgx.QueryTracer) *pgxpool.Pool {
	t.Helper()
	cfg := base.Config()
	cfg.ConnConfig.Tracer = tr
	p, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(p.Close)
	return p
}

// One page is one snapshot: a lead reassigned between the page's reads of two members is shown once (A to B), and
// one reassigned the other way is not skipped (B to A). Without it the page read the first member before the move and
// the second after: the lead twice, or never.
func TestLeadList_OnePageReadsOneSnapshot(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ from, to int }{"A to B": {0, 1}, "B to A": {1, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := crmRepoFixture(t)
			admin := pg.NewTransactor(base)
			tid := tenant.ID(ids.NewV7().String())
			tctx := withTenantCtxFromString(t.Context(), tid.String())
			members := []string{uuid.NewString(), uuid.NewString()}
			now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
			seed := adapters.NewCrmLeadRepository(base, admin)
			var all, moved []string
			for i := range 3 {
				l, err := crmlead.New(crmlead.ID(ids.NewV7().String()), tid, crmlead.Profile{ContactName: "L", PhoneE164: "+9198765000" + string(rune('1'+i)) + "0", City: "Indore", Pincode: "452001"}, members[0], now.Add(time.Duration(i)*time.Minute))
				require.NoError(t, err)
				require.NoError(t, l.Assign(members[i%2], members[0], "", now))
				require.NoError(t, seed.Add(tctx, l))
				all = append(all, l.ID().String())
				if i%2 == tc.from && moved == nil {
					moved = append(moved, l.ID().String())
				}
			}
			tr := &moveTracer{table: "crm_leads", move: func() {
				require.NoError(t, admin.WithinTxPgxTenant(t.Context(), tid.String(), func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `UPDATE crm.crm_leads SET assignee_membership_id = $1 WHERE id = $2`, members[tc.to], moved[0])
					return err
				}))
			}}
			tp := tracedPool(t, base, tr)
			repo := adapters.NewCrmLeadRepository(tp, pg.NewTransactor(tp))
			page, err := repo.ListSorted(tctx, tid, crmlead.ListFilter{Owner: crmlead.OwnerFilter{Restricted: true, Members: members}},
				listquery.Sort{Key: "created", Dir: listquery.Desc}, pagination.Cursor{}, 10)
			require.NoError(t, err)
			require.Positive(t, tr.seen.Load(), "the page read at least one statement")
			var got []string
			for _, it := range page.Items {
				got = append(got, it.Lead.ID().String())
			}
			require.ElementsMatch(t, all, got, "%s: every lead once, none twice, none skipped", name)
		})
	}
}

// The follow-ups worklist reads its owners the same way: one snapshot per page.
func TestFollowUps_OnePageReadsOneSnapshot(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ from, to int }{"A to B": {0, 1}, "B to A": {1, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := crmRepoFixture(t)
			admin := pg.NewTransactor(base)
			tid := tenant.ID(ids.NewV7().String())
			tctx := withTenantCtxFromString(t.Context(), tid.String())
			members := []string{uuid.NewString(), uuid.NewString()}
			now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
			l, err := crmlead.NewFromPurchaseSnapshot(crmlead.ID(ids.NewV7().String()), tid, newSnapshot(t, ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()), now)
			require.NoError(t, err)
			require.NoError(t, adapters.NewCrmLeadRepository(base, admin).Add(tctx, l))
			seed := adapters.NewReminderRepository(base, admin)
			var all []string
			var moved string
			for i := range 3 {
				r, err := reminder.NewManualReminder(reminder.ID(ids.NewV7().String()), tid, l.ID(), members[i%2], members[0], now.Add(time.Duration(i)*time.Hour), "call", now)
				require.NoError(t, err)
				require.NoError(t, seed.Add(tctx, r))
				all = append(all, r.ID().String())
				if i%2 == tc.from && moved == "" {
					moved = r.ID().String()
				}
			}
			tr := &moveTracer{table: "crm.reminders", move: func() {
				require.NoError(t, admin.WithinTxPgxTenant(t.Context(), tid.String(), func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `UPDATE crm.reminders SET assigned_to_membership_id = $1 WHERE id = $2`, members[tc.to], moved)
					return err
				}))
			}}
			tp := tracedPool(t, base, tr)
			repo := adapters.NewReminderRepository(tp, pg.NewTransactor(tp))
			page, err := repo.ListFollowUps(tctx, tid, reminder.FollowUpFilter{Owners: members}, listquery.Sort{Key: "due", Dir: listquery.Asc}, pagination.Cursor{}, 10)
			require.NoError(t, err)
			var got []string
			for _, r := range page.Items {
				got = append(got, r.ID().String())
			}
			require.ElementsMatch(t, all, got, "%s: every reminder once, none twice, none skipped", name)
		})
	}
}
