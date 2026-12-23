package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

type workMembers map[memberid.ID]query.WorkMember

func (w workMembers) GetWorkMember(_ context.Context, _ tenancy.ID, id memberid.ID) (query.WorkMember, error) {
	m, ok := w[id]
	if !ok {
		return query.WorkMember{}, membership.ErrNotFound
	}
	return m, nil
}

func TestMayWork_InactiveMayNot(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	h := query.NewMayWorkHandler(workMembers{
		testMembershipID: {Active: true, Permissions: []string{p.Crm.Leads.Manage}},
		testApproverID:   {Active: false, Permissions: []string{p.Crm.Leads.Manage}},
	})
	ask := func(id memberid.ID, kind query.WorkKind) bool {
		ok, err := h.Handle(t.Context(), query.MayWorkQuery{TenantID: testTenantID, Member: id, Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !ask(testMembershipID, query.WorkLeads) {
		t.Error("an Active holder may work leads")
	}
	if ask(testMembershipID, query.WorkTasks) {
		t.Error("holding leads is not holding tasks")
	}
	if ask(testApproverID, query.WorkLeads) {
		t.Error("an inactive member may not")
	}
	if ask("99999999-9999-9999-9999-999999999999", query.WorkLeads) {
		t.Error("a stranger may not")
	}
}

func TestMayWork_TenantAdminImpliesBoth(t *testing.T) {
	t.Parallel()
	h := query.NewMayWorkHandler(workMembers{testMembershipID: {Active: true, Permissions: []string{permission.IdentityPermissions.Meta.TenantAdmin}}})
	for _, k := range []query.WorkKind{query.WorkLeads, query.WorkTasks} {
		if ok, err := h.Handle(t.Context(), query.MayWorkQuery{TenantID: testTenantID, Member: testMembershipID, Kind: k}); err != nil || !ok {
			t.Errorf("%s: %v, %v", k, ok, err)
		}
	}
	if _, err := h.Handle(t.Context(), query.MayWorkQuery{TenantID: testTenantID, Member: testMembershipID, Kind: "x"}); err == nil {
		t.Error("an unknown kind is refused")
	}
}
