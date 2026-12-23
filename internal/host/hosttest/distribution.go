//go:build integration

package hosttest

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	stddb "github.com/leadkart/leadkart-go/internal/common/testsupport/stddb"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/crmtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	crmreminder "github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host"
)

const DistributionRulesURL = "/api/v1/crm/distribution-rules"

// newDistributionHandlers are the worker's three distribution subscribers on pool, as wireCrm registers them.
func newDistributionHandlers(pool *pgxpool.Pool) []cqrs.EventHandler {
	tx := pg.NewTransactor(pool)
	leads := crmadapters.NewCrmLeadRepository(pool, tx)
	rules := crmadapters.NewDistributionRepository(pool, tx)
	reminders := crmadapters.NewReminderRepository(pool, tx)
	assign := crmcommand.NewAssignLeadHandler(leads, crmadapters.NewAssignmentHistoryRepository(pool, tx), reminders, tx, host.NewProductionHierarchyReader(tx), time.Now,
		func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) })
	create := crmcommand.NewCreateReminderHandler(leads, reminders, tx, time.Now, func() crmreminder.ID { return crmreminder.ID(ids.NewV7().String()) })
	return crmsubscribers.DistributionHandlers(
		crmsubscribers.NewRouteRegisteredLeadsSubscriber(crmcommand.NewRouteLeadHandler(tx, rules, rules, rules, rules, crmadapters.NewOutboxEnqueuer(), time.Now)),
		crmsubscribers.NewAssignRoutedLeadSubscriber(crmcommand.NewAssignRoutedLeadHandler(assign, rules)),
		crmsubscribers.NewFirstCallReminderSubscriber(crmcommand.NewCreateFirstCallReminderHandler(rules, rules, rules, create, crmcommand.FirstCallReminderID)))
}

// distributionBuyer is a company whose buyer may buy, read the CRM and write the distribution rules, with one colleague to route to.
func (f PlatformHTTP) DistributionBuyer(t *testing.T, slug string) (b RegisteredTenant, rep, other CreatedMember) {
	t.Helper()
	b = f.Id.RegisterAndLogin(t, slug)
	rep, other = f.Id.CreateMember(t, b, "rep"), f.Id.CreateMember(t, b, "other")
	p := permission.IdentityPermissions
	b.AccessToken = f.MintBuyerTokenWith(t, b, p.Marketplace.Leads.Browse, p.Marketplace.Leads.Purchase, p.Marketplace.Wallet.Read, p.Marketplace.Purchases.Read,
		p.Crm.Leads.Read, p.Crm.Leads.Manage, p.Crm.Leads.Assign, p.Crm.Leads.ReadAll, p.Crm.DistributionRules.Manage)
	f.SeedAllowance(t, b.TenantID, 5)
	return b, rep, other
}

func (f PlatformHTTP) PutRules(t *testing.T, b RegisteredTenant, body crmports.SetDistributionRulesRequest, hdr map[string]string) HttpResp {
	t.Helper()
	return f.Id.DoWithHeaders(t, http.MethodPut, DistributionRulesURL, b.AccessToken, body, hdr)
}

func (f PlatformHTTP) CrmLead(t *testing.T, b RegisteredTenant, purchaseID string) (assignee string, ok bool) {
	t.Helper()
	l, err := crmadapters.NewCrmLeadRepository(f.Pool, pg.NewTransactor(f.Pool)).GetBySourcePurchaseID(t.Context(), tenancy.ID(b.TenantID), purchaseID)
	if err != nil {
		return "", false
	}
	return l.AssigneeMembershipID(), true
}

// DistributionPicks counts the pick log the router left, in the company's own transaction.
func (f PlatformHTTP) DistributionPicks(t *testing.T, b RegisteredTenant) int {
	t.Helper()
	return int(TenantRead(t, f.Pool, b.TenantID, func(ctx context.Context, q *stddb.Queries) (int64, error) { return q.CountDistributionPicks(ctx) }))
}

// firstCalls is how many pending first-call reminders the member holds.
func (f PlatformHTTP) FirstCalls(t *testing.T, b RegisteredTenant, membershipID string) (n int) {
	t.Helper()
	if err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenancy.ID(b.TenantID), func(ctx context.Context, tx pgx.Tx) (err error) {
		n, err = crmtest.PendingRemindersOfType(ctx, tx, tenancy.ID(b.TenantID), membershipID, "first_call")
		return err
	}); err != nil {
		t.Fatalf("first-call reminders: %v", err)
	}
	return n
}
