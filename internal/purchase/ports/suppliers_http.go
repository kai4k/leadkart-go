package ports

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"net/http"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// supplierRoutes registers the supplier master:
//
//	POST  /api/v1/purchase/suppliers                    create
//	GET   /api/v1/purchase/suppliers                    list (keyset; ?active=active|inactive&kind=&missing=state|drug_licence|mfg_licence)
//	GET   /api/v1/purchase/suppliers/options            picker entries
//	GET   /api/v1/purchase/suppliers/{supplierId}       read (what is owed only to a reader of bills or payments)
//	PATCH /api/v1/purchase/suppliers/{supplierId}       update
//	POST  /api/v1/purchase/suppliers/{supplierId}/deactivate | reactivate
//	GET   /api/v1/purchase/suppliers/{supplierId}/ledger-entries  the statement: bills, payments, debit notes
//	GET   /api/v1/purchase/suppliers/{supplierId}/credits         what stands to the company's credit, to apply
//
// The statement and the credits are money: they take purchase.bills.read or purchase.payments.read, not the master's read.
func (s server) supplierRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	pu := permission.IdentityPermissions.Purchase
	p := pu.Suppliers
	read := authn.RequirePermission(verifier, validator, p.Read)
	manage := authn.RequirePermission(verifier, validator, p.Manage)
	money := authn.RequireAnyPermission(verifier, validator, pu.Bills.Read, pu.Payments.Read)
	mux.Handle("POST /api/v1/purchase/suppliers", manage(http.HandlerFunc(s.createSupplier)))
	mux.Handle("GET /api/v1/purchase/suppliers", read(http.HandlerFunc(s.listSuppliers)))
	mux.Handle("GET /api/v1/purchase/suppliers/options", read(http.HandlerFunc(s.supplierOptions)))
	mux.Handle("GET /api/v1/purchase/suppliers/{supplierId}", read(http.HandlerFunc(s.getSupplier)))
	mux.Handle("PATCH /api/v1/purchase/suppliers/{supplierId}", manage(http.HandlerFunc(s.updateSupplier)))
	mux.Handle("POST /api/v1/purchase/suppliers/{supplierId}/deactivate", manage(s.switchSupplier(command.SupplierDeactivate)))
	mux.Handle("POST /api/v1/purchase/suppliers/{supplierId}/reactivate", manage(s.switchSupplier(command.SupplierReactivate)))
	mux.Handle("GET /api/v1/purchase/suppliers/{supplierId}/ledger-entries", money(http.HandlerFunc(s.supplierStatement)))
	mux.Handle("GET /api/v1/purchase/suppliers/{supplierId}/credits", money(http.HandlerFunc(s.supplierCredits)))
}

// detailsOf merges the fields a request states over a base set; a field the request omits keeps its value.
func detailsOf(req SupplierRequest, base supplier.Details) supplier.Details {
	d := base
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&d.Name, req.Name)
	if req.Kind != nil {
		d.Kind = supplier.Kind(*req.Kind)
	}
	set(&d.GSTIN, req.GSTIN)
	set(&d.PAN, req.PAN)
	set(&d.StateCode, req.StateCode)
	set(&d.Address, req.Address)
	set(&d.Phone, req.Phone)
	set(&d.Email, req.Email)
	if req.PaymentTermsDays != nil {
		d.PaymentTermsDays = *req.PaymentTermsDays
	}
	set(&d.MSMEUdyam, req.MSMEUdyam)
	if req.MSMECategory != nil {
		d.MSMECategory = supplier.MSMECategory(*req.MSMECategory)
	}
	set(&d.DrugLicence, req.DrugLicence)
	set(&d.MfgLicence, req.MfgLicence)
	return d
}

func (s server) createSupplier(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	var req SupplierRequest
	if !decode(w, r, &req) {
		return
	}
	out, err := s.a.Commands.CreateSupplier.Handle(r.Context(), command.CreateSupplierCommand{TenantID: tid, Actor: actor, Details: detailsOf(req, supplier.Details{})})
	if err != nil {
		s.fail(w, r, err, "create supplier")
		return
	}
	created(w, out.SupplierID.String(), "", nil)
}

// readSupplier reads the supplier as its GET answers it to the caller: what is owed to it and the
// advances paid are money, shown only to a holder of purchase.bills.read or purchase.payments.read
// (PUR-I5); the godown and the purchase executive read the master without them.
func (s server) readSupplier(ctx context.Context, tid tenancy.ID, id string) (SupplierDto, error) {
	pu := permission.IdentityPermissions.Purchase
	withBalance := authn.Satisfies(ctx, pu.Bills.Read) || authn.Satisfies(ctx, pu.Payments.Read)
	v, err := s.a.Queries.GetSupplier.Handle(ctx, query.GetSupplierQuery{TenantID: tid, SupplierID: supplier.ID(id), WithBalance: withBalance})
	if err != nil {
		return SupplierDto{}, err
	}
	return supplierDto(v), nil
}

func (s server) getSupplier(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "supplierId")
	if !ok {
		return
	}
	dto, err := s.readSupplier(r.Context(), tid, id)
	if err != nil {
		s.fail(w, r, err, "get supplier")
		return
	}
	writeOK(w, dto)
}

func (s server) updateSupplier(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "supplierId")
	if !ok {
		return
	}
	var req SupplierRequest
	if !decode(w, r, &req) {
		return
	}
	cur, err := s.a.Queries.GetSupplier.Handle(r.Context(), query.GetSupplierQuery{TenantID: tid, SupplierID: supplier.ID(id)})
	if err != nil {
		s.fail(w, r, err, "update supplier")
		return
	}
	_, err = s.a.Commands.ChangeSupplier.Handle(r.Context(), command.ChangeSupplierCommand{TenantID: tid, SupplierID: supplier.ID(id),
		Change: command.SupplierUpdate, Details: detailsOf(req, cur.Supplier.Details())})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Suppliers.Read, "update supplier", err, func(ctx context.Context) (SupplierDto, error) {
		return s.readSupplier(ctx, tid, id)
	})
}

func (s server) switchSupplier(change command.SupplierChange) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := pathID(w, r, "supplierId")
		if !ok {
			return
		}
		_, err := s.a.Commands.ChangeSupplier.Handle(r.Context(), command.ChangeSupplierCommand{TenantID: tid, SupplierID: supplier.ID(id), Change: change})
		answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Suppliers.Read, string(change)+" supplier", err, func(ctx context.Context) (SupplierDto, error) {
			return s.readSupplier(ctx, tid, id)
		})
	}
}

func (s server) listSuppliers(w http.ResponseWriter, r *http.Request) {
	q, ok := s.suppliersListRequest(w, r)
	if !ok {
		return
	}
	page, err := s.a.Queries.ListSuppliers.Handle(r.Context(), q)
	if err != nil {
		s.fail(w, r, err, "list suppliers")
		return
	}
	writeOK(w, listOf(page, supplierRowDto))
}

// suppliersListRequest reads the list's filters and page; the list and its export share it.
func (s server) suppliersListRequest(w http.ResponseWriter, r *http.Request) (query.ListSuppliersQuery, bool) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return query.ListSuppliersQuery{}, false
	}
	q := r.URL.Query()
	filter := query.SupplierFilter{Active: q.Get("active"), Kind: q.Get("kind"), Missing: strings.TrimSpace(q.Get("missing"))}
	p, ok := searchPageQuery(w, r, func(text string) pagination.Binding {
		return filter.Filtered(pagination.BindTenant(pagination.ListPurchaseSuppliers, tid), text)
	})
	if !ok {
		return query.ListSuppliersQuery{}, false
	}
	return query.ListSuppliersQuery{TenantID: tid, Page: p, Filter: filter}, true
}

func (s server) supplierOptions(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	opts, err := s.a.Queries.SupplierOptions.Handle(r.Context(), query.SupplierOptionsQuery{TenantID: tid})
	if err != nil {
		s.fail(w, r, err, "supplier options")
		return
	}
	out := make([]SupplierOptionDto, 0, len(opts))
	for _, o := range opts {
		out = append(out, SupplierOptionDto{ID: o.ID, Name: o.Name, Kind: o.Kind, StateCode: o.StateCode, IsActive: o.Active})
	}
	writeOK(w, SupplierOptionsResponse{Items: out})
}

func (s server) supplierStatement(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "supplierId")
	if !ok {
		return
	}
	p, ok := pageQuery(w, r, query.StatementFiltered(pagination.BindTenant(pagination.ListPurchaseStatement, tid), id))
	if !ok {
		return
	}
	page, err := s.a.Queries.SupplierStatement.Handle(r.Context(), query.SupplierStatementQuery{TenantID: tid, SupplierID: supplier.ID(id), Page: p})
	if err != nil {
		s.fail(w, r, err, "supplier statement")
		return
	}
	writeOK(w, listOf(page, ledgerRowDto))
}

// supplierCredits answers what stands to the company's credit with a supplier, to apply (apply-credit spec
// 2026-12-14): its payments' money on account, its opening payables below zero and its bill-less issued debit notes'
// credit not yet applied, oldest date first, and their sum.
func (s server) supplierCredits(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "supplierId")
	if !ok {
		return
	}
	v, err := s.a.Queries.GetSupplierCredits.Handle(r.Context(), query.GetSupplierCreditsQuery{TenantID: tid, SupplierID: supplier.ID(id)})
	if err != nil {
		s.fail(w, r, err, "supplier credits")
		return
	}
	writeOK(w, supplierCreditsDto(v))
}
