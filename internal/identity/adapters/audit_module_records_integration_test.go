//go:build integration

//
// SQL-CONTRACT COVERAGE (W3-5 L28): the company feed filtered by module (from the route of an edge write row,
// from the action prefix of an event row) and by record (the ids in the row's path).
// arch-test:raw-sql-reason — the feed's rows are written by the audit middleware in production; the test
// inserts them directly with chosen actions, payloads and times, which no repository can.
//
// SQL-CONTRACT COVERAGE (W3-5 L28): the company feed filtered by module (from the route of an edge write row,
// from the action prefix of an event row) and by record (the ids in the row's path).
// arch-test:no-timeout-needed — a handful of single-statement queries on t.Context().

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
)

func TestAuditList_ModuleAndRecords(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	reader := adapters.NewAuditReaderPG(pool, tx)
	tn := uuid.MustParse(seedTenant(t, adapters.NewTenantRepository(pool, tx)).ID().String())
	lead, loser, order := ids.NewV7(), ids.NewV7(), ids.NewV7()

	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	n := 0
	insert := func(action, payload string) uuid.UUID {
		t.Helper()
		id := ids.NewV7()
		n++
		_, err := pool.Exec(t.Context(), `INSERT INTO common.audit_log_entry (id, action, tenant_id, occurred_at_utc, duration_ms, succeeded, payload)
			VALUES ($1, $2, $3, $4, 1, true, $5::jsonb)`, id, action, tn, t0.Add(time.Duration(n)*time.Minute), payload)
		require.NoError(t, err)
		return id
	}
	write := func(route, pathIDs string) uuid.UUID {
		return insert(audit.ActionAPIWrite, `{"route":"`+route+`","path_ids":`+pathIDs+`}`)
	}
	crmWrite := write("PATCH /api/v1/crm/leads/{leadId}", `{"leadId":"`+lead.String()+`"}`)
	crmEvent := insert("crm.lead.assigned.v1", `{}`)
	loserWrite := write("POST /api/v1/crm/leads/{leadId}/notes", `{"leadId":"`+loser.String()+`"}`)
	orderWrite := write("POST /api/v1/orders/{orderId}/confirm", `{"orderId":"`+order.String()+`"}`)
	targets := write("PUT /api/v1/sales-targets/{targetId}", `{"targetId":"invalid:abc"}`)
	users := write("PATCH /api/v1/users/{userId}", `{}`)
	tenantWrite := write("PATCH /api/v1/tenants/{tenantId}/settings", `{"tenantId":"`+tn.String()+`"}`)
	company := write("PUT /api/v1/company/profile", `{}`)
	unrouted := insert(audit.ActionAPIWrite, `{}`)

	list := func(f audit.TenantFilter) []uuid.UUID {
		t.Helper()
		rows, resume, err := reader.ListByTenant(t.Context(), tn, f, pagination.FirstPageSortValue(), uuid.Max, 100)
		require.NoError(t, err)
		require.Nil(t, resume, "the read reached the end of the feed")
		out := make([]uuid.UUID, 0, len(rows))
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	mod := func(m ...string) audit.TenantFilter { return audit.TenantFilter{Modules: m} }
	rec := func(id ...uuid.UUID) audit.TenantFilter { return audit.TenantFilter{RecordIDs: id} }

	require.Len(t, list(audit.TenantFilter{}), 9)
	require.Equal(t, []uuid.UUID{loserWrite, crmEvent, crmWrite}, list(mod("crm")), "a route's segment and an event's prefix, newest first")
	require.Equal(t, []uuid.UUID{targets, orderWrite}, list(mod("orders")), "sales targets are part of orders")
	require.Equal(t, []uuid.UUID{tenantWrite, users}, list(mod("identity")))
	require.Equal(t, []uuid.UUID{company}, list(mod("companysettings")))
	require.Equal(t, []uuid.UUID{targets, orderWrite, loserWrite, crmEvent, crmWrite}, list(mod("crm", "orders")))
	require.NotContains(t, list(mod("crm", "orders", "identity", "companysettings")), unrouted, "a write that no route answered belongs to no module")
	require.Equal(t, []uuid.UUID{loserWrite, crmWrite}, list(rec(lead, loser)), "a lead and the lead merged into it")
	require.Empty(t, list(rec(tn)), "the company's own id in a path is no record")
	require.Empty(t, list(rec(ids.NewV7())))
	require.Equal(t, []uuid.UUID{orderWrite}, list(audit.TenantFilter{Modules: []string{"orders"}, RecordIDs: []uuid.UUID{lead, order}}))
	require.Equal(t, []uuid.UUID{crmWrite}, list(audit.TenantFilter{RecordIDs: []uuid.UUID{lead, loser}, To: t0.Add(3 * time.Minute)}))
}
