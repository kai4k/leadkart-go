package ports

import (
	"context"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
)

// materialRoutes registers packing material as stock:
//
//	POST  /api/v1/purchase/materials                          create
//	GET   /api/v1/purchase/materials                          list (keyset; ?active=active|inactive)
//	GET   /api/v1/purchase/materials/options                  picker entries
//	GET   /api/v1/purchase/materials/{materialId}             read
//	PATCH /api/v1/purchase/materials/{materialId}             update
//	POST  /api/v1/purchase/materials/{materialId}/deactivate | reactivate
//	POST  /api/v1/purchase/materials/{materialId}/adjustments count the stock up or down by hand
//	GET   /api/v1/purchase/materials/{materialId}/movements   the ledger (keyset)
func (s server) materialRoutes(mux *http.ServeMux, verifier authn.Verifier, validator authn.StampValidator) {
	p := permission.IdentityPermissions.Purchase.Materials
	read := authn.RequirePermission(verifier, validator, p.Read)
	manage := authn.RequirePermission(verifier, validator, p.Manage)
	mux.Handle("POST /api/v1/purchase/materials", manage(http.HandlerFunc(s.createMaterial)))
	mux.Handle("GET /api/v1/purchase/materials", read(http.HandlerFunc(s.listMaterials)))
	mux.Handle("GET /api/v1/purchase/materials/options", read(http.HandlerFunc(s.materialOptions)))
	mux.Handle("GET /api/v1/purchase/materials/{materialId}", read(http.HandlerFunc(s.getMaterial)))
	mux.Handle("PATCH /api/v1/purchase/materials/{materialId}", manage(http.HandlerFunc(s.updateMaterial)))
	mux.Handle("POST /api/v1/purchase/materials/{materialId}/deactivate", manage(s.switchMaterial(command.MaterialDeactivate)))
	mux.Handle("POST /api/v1/purchase/materials/{materialId}/reactivate", manage(s.switchMaterial(command.MaterialReactivate)))
	mux.Handle("POST /api/v1/purchase/materials/{materialId}/adjustments", manage(http.HandlerFunc(s.adjustMaterial)))
	mux.Handle("GET /api/v1/purchase/materials/{materialId}/movements", read(http.HandlerFunc(s.materialMovements)))
}

func materialDetailsOf(req MaterialRequest, base material.Details) material.Details {
	d := base
	if req.Name != nil {
		d.Name = *req.Name
	}
	if req.Unit != nil {
		d.Unit = *req.Unit
	}
	if req.HSN != nil {
		d.HSN = *req.HSN
	}
	if req.GSTRateBps != nil {
		d.GSTRateBps = *req.GSTRateBps
	}
	if req.ReorderLevel != nil {
		d.ReorderLevel = *req.ReorderLevel
	}
	return d
}

func (s server) readMaterial(ctx context.Context, tid tenancy.ID, id string) (MaterialDto, error) {
	v, err := s.a.Queries.GetMaterial.Handle(ctx, query.GetMaterialQuery{TenantID: tid, MaterialID: material.ID(id)})
	if err != nil {
		return MaterialDto{}, err
	}
	return materialDto(v), nil
}

func (s server) createMaterial(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	var req MaterialRequest
	if !decode(w, r, &req) {
		return
	}
	out, err := s.a.Commands.CreateMaterial.Handle(r.Context(), command.CreateMaterialCommand{TenantID: tid, Actor: actor, Details: materialDetailsOf(req, material.Details{})})
	if err != nil {
		s.fail(w, r, err, "create material")
		return
	}
	created(w, out.MaterialID.String(), "", nil)
}

func (s server) getMaterial(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "materialId")
	if !ok {
		return
	}
	dto, err := s.readMaterial(r.Context(), tid, id)
	if err != nil {
		s.fail(w, r, err, "get material")
		return
	}
	writeOK(w, dto)
}

func (s server) updateMaterial(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "materialId")
	if !ok {
		return
	}
	var req MaterialRequest
	if !decode(w, r, &req) {
		return
	}
	cur, err := s.a.Queries.GetMaterial.Handle(r.Context(), query.GetMaterialQuery{TenantID: tid, MaterialID: material.ID(id)})
	if err != nil {
		s.fail(w, r, err, "update material")
		return
	}
	_, err = s.a.Commands.ChangeMaterial.Handle(r.Context(), command.ChangeMaterialCommand{TenantID: tid, MaterialID: material.ID(id),
		Change: command.MaterialUpdate, Details: materialDetailsOf(req, cur.Material.Details())})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Materials.Read, "update material", err, func(ctx context.Context) (MaterialDto, error) {
		return s.readMaterial(ctx, tid, id)
	})
}

func (s server) switchMaterial(change command.MaterialChange) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, tid, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := pathID(w, r, "materialId")
		if !ok {
			return
		}
		_, err := s.a.Commands.ChangeMaterial.Handle(r.Context(), command.ChangeMaterialCommand{TenantID: tid, MaterialID: material.ID(id), Change: change})
		answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Materials.Read, string(change)+" material", err, func(ctx context.Context) (MaterialDto, error) {
			return s.readMaterial(ctx, tid, id)
		})
	}
}

func (s server) adjustMaterial(w http.ResponseWriter, r *http.Request) {
	actor, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "materialId")
	if !ok {
		return
	}
	var req MaterialAdjustRequest
	if !decode(w, r, &req) {
		return
	}
	_, err := s.a.Commands.ChangeMaterial.Handle(r.Context(), command.ChangeMaterialCommand{TenantID: tid, Actor: actor, MaterialID: material.ID(id),
		Change: command.MaterialAdjust, Delta: req.Delta, Reason: req.Reason})
	answerWrite(w, r, s, permission.IdentityPermissions.Purchase.Materials.Read, "adjust material", err, func(ctx context.Context) (MaterialDto, error) {
		return s.readMaterial(ctx, tid, id)
	})
}

func (s server) listMaterials(w http.ResponseWriter, r *http.Request) {
	q, ok := s.materialsListRequest(w, r)
	if !ok {
		return
	}
	page, err := s.a.Queries.ListMaterials.Handle(r.Context(), q)
	if err != nil {
		s.fail(w, r, err, "list materials")
		return
	}
	writeOK(w, listOf(page, materialRowDto))
}

// materialsListRequest reads the list's filters and page; the list and its export share it.
func (s server) materialsListRequest(w http.ResponseWriter, r *http.Request) (query.ListMaterialsQuery, bool) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return query.ListMaterialsQuery{}, false
	}
	p, ok := pageQuery(w, r, query.MaterialsFiltered(pagination.BindTenant(pagination.ListPurchaseMaterials, tid), r.URL.Query().Get("active")))
	if !ok {
		return query.ListMaterialsQuery{}, false
	}
	return query.ListMaterialsQuery{TenantID: tid, Active: r.URL.Query().Get("active"), Page: p}, true
}

func (s server) materialOptions(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	opts, err := s.a.Queries.MaterialOptions.Handle(r.Context(), query.MaterialOptionsQuery{TenantID: tid})
	if err != nil {
		s.fail(w, r, err, "material options")
		return
	}
	out := make([]MaterialOptionDto, 0, len(opts))
	for _, o := range opts {
		out = append(out, MaterialOptionDto{ID: o.ID, Name: o.Name, Unit: o.Unit, HSN: o.HSN, GSTRateBps: o.GSTRateBps, QuantityOnHand: o.OnHand, IsActive: o.Active})
	}
	writeOK(w, MaterialOptionsResponse{Items: out})
}

func (s server) materialMovements(w http.ResponseWriter, r *http.Request) {
	_, tid, ok := actorTenant(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "materialId")
	if !ok {
		return
	}
	p, ok := pageQuery(w, r, query.MovementsFiltered(pagination.BindTenant(pagination.ListPurchaseMaterialMoves, tid), id))
	if !ok {
		return
	}
	page, err := s.a.Queries.ListMaterialMovements.Handle(r.Context(), query.ListMaterialMovementsQuery{TenantID: tid, MaterialID: material.ID(id), Page: p})
	if err != nil {
		s.fail(w, r, err, "material movements")
		return
	}
	writeOK(w, listOf(page, movementDto))
}
