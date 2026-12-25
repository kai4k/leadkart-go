package command_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

func newUpdate(repo product.Repository, mode string) command.UpdateProductHandler {
	pol, _ := policyLists(mode)
	return command.NewUpdateProductHandler(repo, pol, func() time.Time { return fixedNow })
}

// A product moves to another entry of the company rate list; an explicit 0% entry
// is applied as 0. A deactivated or unknown entry is refused and nothing changes.
func TestUpdateProductHandler_GSTMovesToAnotherListEntry(t *testing.T) {
	t.Parallel()
	repo := newFakeProductRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	p := seedProduct(t, repo, tid, actor, "GST-0")
	pol, l := policyLists(commercepolicy.DrugScheduleOptional)
	h := command.NewUpdateProductHandler(repo, pol, func() time.Time { return fixedNow })

	for _, tc := range []struct {
		id   string
		want []string
	}{{l.retired, []string{product.CodeInactive}}, {uuid.NewString(), []string{product.CodeNotInList}}, {"", []string{product.CodeRequired}}} {
		err := h.Handle(t.Context(), command.UpdateProductCommand{TenantID: tid, ProductID: p.ID(), ActorMembershipID: actor, GSTRateID: &tc.id})
		if got := fieldCodes(t, err, "gst_rate_id"); !slices.Equal(got, tc.want) {
			t.Fatalf("rate %q: codes %v, want %v", tc.id, got, tc.want)
		}
	}
	nilID := l.nilRated
	if err := h.Handle(t.Context(), command.UpdateProductCommand{TenantID: tid, ProductID: p.ID(), ActorMembershipID: actor, GSTRateID: &nilID}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	got, _ := repo.GetByID(t.Context(), tid, p.ID())
	if rateOf(got) != 0 || got.GSTRateID() != l.nilRated {
		t.Fatalf("rate %d id %s after choosing the nil entry", rateOf(got), got.GSTRateID())
	}
}

// ADR 0073: an inactive class cannot be newly set on a product, but a product that already
// carries it keeps it (an update that names the same class passes) and can clear it or move to an
// active class.
func TestUpdateProductHandler_InactiveDrugScheduleClassIsKeptNotNewlySet(t *testing.T) {
	t.Parallel()
	repo := newFakeProductRepo()
	tid, actor := newTenantID(t), newMembershipID(t)
	pol, l := policyLists(commercepolicy.DrugScheduleOptional)
	h := command.NewUpdateProductHandler(repo, pol, func() time.Time { return fixedNow })
	set := func(p *product.Product, id string) error {
		return h.Handle(t.Context(), command.UpdateProductCommand{TenantID: tid, ProductID: p.ID(), ActorMembershipID: actor, DrugSchedule: &id})
	}

	fresh := seedProduct(t, repo, tid, actor, "INACT-NEW")
	if got := fieldCodes(t, set(fresh, l.classOff), "drug_schedule"); !slices.Equal(got, []string{product.CodeInactive}) {
		t.Fatalf("newly setting an inactive class: %v, want inactive", got)
	}

	carrying := seedProduct(t, repo, tid, actor, "INACT-HAS")
	cls := l.classOff
	if err := carrying.Update(actor, product.UpdateSpec{DrugScheduleClassID: &cls}, fixedNow); err != nil {
		t.Fatalf("seed class: %v", err)
	}
	if err := set(carrying, l.classOff); err != nil {
		t.Fatalf("a product that already carries the inactive class keeps it: %v", err)
	}
	if got, _ := repo.GetByID(t.Context(), tid, carrying.ID()); got.DrugScheduleClassID() != l.classOff {
		t.Fatalf("the carried class changed to %q", got.DrugScheduleClassID())
	}
	if err := set(carrying, l.classA); err != nil {
		t.Fatalf("moving to an active class: %v", err)
	}
	if err := set(carrying, l.classOff); err == nil {
		t.Fatal("moving back to the inactive class must be refused once it was left")
	}
}
