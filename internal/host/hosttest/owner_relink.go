//go:build integration

package hosttest

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// newOwnerRelink is CRM's owner relink over pool, built as the worker builds it (lane OW).
func newOwnerRelink(pool *pgxpool.Pool) *crmsubscribers.OwnerRelinkSubscriber {
	tx := pg.NewTransactor(pool)
	dir := bridges.NewOwnerDirectory(tx)
	return crmsubscribers.NewOwnerRelinkSubscriber(crmcommand.NewClaimOwnersHandler(tx, crmadapters.NewCrmLeadRepository(pool, tx),
		dir, crmadapters.NewAssignmentHistoryRepository(pool, tx), time.Now,
		func() assignmenthistory.ID { return assignmenthistory.ID(ids.NewV7().String()) }, ids.NewV7).WithPersons(dir))
}

// importCustomers sends rows as a dry run, then commits them under the dry run's import id; it answers
// both runs' results.
func (r *ConformanceRig) ImportCustomers(t *testing.T, rows ...crmcommand.ImportCustomerRow) (dry, committed []bulkimport.Landed) {
	t.Helper()
	res := r.F.DoWithHeaders(t, http.MethodPost, CustomersBulkURL, r.Owner.AccessToken,
		bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{DryRun: true, FileName: "customers.xlsx", LastChunk: true, Rows: rows},
		map[string]string{"X-Forwarded-For": "198.51.100.41"})
	r.F.WantStatus(t, "the customers dry run", res, http.StatusOK)
	answer := DecodeInto[LandedAnswer](t, res.Body)
	committed = r.Post(t, CustomersBulkURL, bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{
		ImportID: answer.ImportID, FileName: "customers.xlsx", LastChunk: true, Rows: rows})
	return answer.Results, committed
}

// lead is the customer as the admin reads it.
func (r *ConformanceRig) Lead(t *testing.T, id string) crmports.LeadDto {
	t.Helper()
	res := r.F.Do(t, http.MethodGet, "/api/v1/crm/leads/"+id, r.Owner.AccessToken, nil)
	r.F.WantStatus(t, "read the customer", res, http.StatusOK)
	return DecodeInto[crmports.LeadDto](t, res.Body)
}

// waitOwner waits until the customer is assigned to member and no longer misses its owner.
func (r *ConformanceRig) WaitOwner(t *testing.T, id, member string) {
	t.Helper()
	WaitFor(t, "the customer assigned to "+member, func() bool {
		l := r.Lead(t, id)
		return l.AssigneeMembershipID == member && !slices.Contains(completeness.Fields(l.MissingFields), crmlead.FieldOwner)
	})
}

// addMember adds a member with mobile ("" for none) through POST /users and answers its membership id.
func (r *ConformanceRig) AddMember(t *testing.T, prefix, mobile string) (string, HttpResp) {
	t.Helper()
	gen := r.F.Gen(t)
	res := r.F.AuthedJSON(t, http.MethodPost, "/api/v1/users", r.Owner.AccessToken, ports.CreateUserRequest{
		// The first name carries the label (and the fixture token): a test that searches the
		// member picker by name needs a substring it knows is there.
		Email: gen.Email(prefix), Password: gen.Password(), FirstName: gen.Label(prefix), LastName: gen.LastName(), Mobile: mobile})
	if res.Status != http.StatusCreated {
		return "", res
	}
	return DecodeInto[ports.CreateUserResponse](t, res.Body).MembershipID, res
}

func (r *ConformanceRig) MustAddMember(t *testing.T, prefix, mobile string) string {
	t.Helper()
	id, res := r.AddMember(t, prefix, mobile)
	if id == "" {
		t.Fatalf("add %s: %d %s", prefix, res.Status, res.Body)
	}
	return id
}

// setMobile gives the member mobile through the profile update.
func (r *ConformanceRig) SetMobile(t *testing.T, member, mobile string) HttpResp {
	t.Helper()
	return r.F.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+member+"/profile", r.Owner.AccessToken,
		map[string]any{"designation": "", "department": "", "status_message": "", "mobile": mobile})
}

// ownerRelinkHandlers are the relink's handlers as the worker registers them, or its chunk handler only. Each
// message a handler consumed without error is recorded in consumed by [ownerRelinkKey], the barrier a test
// waits on before it asserts that a claim did not happen.
func ownerRelinkHandlers(sub *crmsubscribers.OwnerRelinkSubscriber, chunksOnly bool, consumed *sync.Map) []cqrs.EventHandler {
	hs := crmsubscribers.OwnerRelinkHandlers(sub)
	if chunksOnly {
		hs = []cqrs.EventHandler{cqrs.NewEventHandler(crmsubscribers.HandlerOwnerRelinkCustomers, sub.HandleCustomersImported)}
	}
	safe := messaging.ReplaySafeHandlerNames(hs)
	for i, h := range hs {
		observed := cqrs.EventHandler(consumedHandler{EventHandler: h, consumed: consumed})
		if slices.Contains(safe, h.HandlerName()) {
			observed = messaging.ReplaySafe(observed)
		}
		hs[i] = observed
	}
	return hs
}

// consumedHandler records every message its handler consumed without error.
type consumedHandler struct {
	cqrs.EventHandler
	consumed *sync.Map
}

func (h consumedHandler) Handle(ctx context.Context, event any) error {
	if err := h.EventHandler.Handle(ctx, event); err != nil {
		return err
	}
	switch e := event.(type) {
	case *identityevents.MembershipProfileUpdatedV1:
		if !e.MobileChanged {
			break
		}
		h.consumed.Store(OwnerRelinkKey("profile", e.MembershipID.String()), true)
	case *crmevents.CustomersImportedV1:
		for _, id := range e.LeadIDs {
			h.consumed.Store(OwnerRelinkKey("customers", id.String()), true)
		}
	}
	return nil
}

// ownerRelinkKey names a consumed message: a member's profile update that changed their mobile, or the chunk
// that landed a customer.
func OwnerRelinkKey(kind, id string) string { return kind + ":" + id }

// waitRelinked waits until the owner relink has consumed the message key names.
func (r *ConformanceRig) WaitRelinked(t *testing.T, what, key string) {
	t.Helper()
	WaitFor(t, what, func() bool { _, ok := r.ownerRelinked.Load(key); return ok })
}
