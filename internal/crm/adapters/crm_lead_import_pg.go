package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// AddMany satisfies [crmlead.Repository]: the customers of one workbook import chunk, all of tenantID,
// in ONE multi-row INSERT ... SELECT FROM unnest (InsertCrmLeads; ADR 0080: never COPY), joining the
// chunk's transaction when ctx carries one, else its own under [pg.TxScopeTenant] (the GUC bound from
// the explicit tenantID, ADR 0062). A present phone the company already holds is [crmlead.ErrPhoneTaken].
// The leads' Registered events reach the outbox in the same transaction, as one batched event.
func (r *CrmLeadRepository) AddMany(ctx context.Context, tenantID tenancy.ID, ls []*crmlead.CrmLead) error {
	if len(ls) == 0 {
		return nil
	}
	rows, err := insertLeadsParams(tenantID, ls)
	if err != nil {
		return err
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).InsertCrmLeads(ctx, rows); err != nil {
			if taken := mapPhoneTaken(err); errors.Is(taken, crmlead.ErrPhoneTaken) {
				return taken
			}
			if mapped := mapSourceKeyTaken(err); errors.Is(mapped, crmlead.ErrSourceKeyTaken) {
				return mapped
			}
			return fmt.Errorf("crm lead repo: insert many: %w", err)
		}
		return drainLeadsEvents(ctx, tx, tenantID, ls)
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

// insertLeadsParams is the column arrays of [CrmLeadRepository.AddMany], one element per lead; a
// missing optional value is the array's neutral element ("" for a text, NULL for a uuid or an
// instant), stored NULL by the statement.
func insertLeadsParams(tenantID tenancy.ID, ls []*crmlead.CrmLead) (db.InsertCrmLeadsParams, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return db.InsertCrmLeadsParams{}, fmt.Errorf("crm lead repo: %w", err)
	}
	n := len(ls)
	texts := func() []string { return make([]string, 0, n) }
	rows := db.InsertCrmLeadsParams{
		TenantID: tid, Stages: texts(), Temperatures: texts(), ContactNames: texts(), Phones: texts(),
		Cities: texts(), Districts: texts(), StateCodes: texts(), Pincodes: texts(), BusinessTypes: texts(),
		MedicineSystems: texts(), OrderValues: texts(), BuyTimelines: texts(), Gstins: texts(),
		AddressLine1s: texts(), AddressLine2s: texts(), DrugLicenceNumbers: texts(), ContactPersons: texts(), ExtraProfiles: texts(),
		PendingOwnerMobiles: texts(), PendingOwnerEmails: texts(),
		LostReasons: texts(), LostReasonCodes: texts(), ProductRanges: texts(), DosageForms: texts(), PendingNotes: texts(),
	}
	for _, l := range ls {
		if err := importableLead(tenantID, l); err != nil {
			return db.InsertCrmLeadsParams{}, err
		}
		id, err := pgconv.ParseUUID("lead id", l.ID().String())
		if err != nil {
			return db.InsertCrmLeadsParams{}, fmt.Errorf("crm lead repo: %w", err)
		}
		p := l.Profile()
		rows.Ids = append(rows.Ids, id)
		rows.Stages = append(rows.Stages, l.Stage().String())
		rows.Temperatures = append(rows.Temperatures, l.Temperature().String())
		rows.ContactNames = append(rows.ContactNames, p.ContactName)
		rows.Phones = append(rows.Phones, p.PhoneE164)
		rows.Cities = append(rows.Cities, p.City)
		rows.Districts = append(rows.Districts, p.District)
		rows.StateCodes = append(rows.StateCodes, p.StateCode)
		rows.Pincodes = append(rows.Pincodes, p.Pincode)
		rows.BusinessTypes = append(rows.BusinessTypes, p.BusinessType.String())
		rows.MedicineSystems = append(rows.MedicineSystems, p.MedicineSystem.String())
		rows.OrderValues = append(rows.OrderValues, p.OrderValue.String())
		rows.BuyTimelines = append(rows.BuyTimelines, p.BuyTimeline.String())
		rows.HasDrugLicences = append(rows.HasDrugLicences, p.HasDrugLicence)
		rows.HasGsts = append(rows.HasGsts, p.HasGst)
		rows.GstVerifieds = append(rows.GstVerifieds, p.GstVerified)
		rows.Gstins = append(rows.Gstins, p.GSTIN)
		rows.AddressLine1s = append(rows.AddressLine1s, p.AddressLine1)
		rows.AddressLine2s = append(rows.AddressLine2s, p.AddressLine2)
		rows.DrugLicenceNumbers = append(rows.DrugLicenceNumbers, p.DrugLicenceNumbers)
		rows.ContactPersons = append(rows.ContactPersons, p.ContactPerson)
		extra, err := json.Marshal(p.Extra)
		if err != nil {
			return db.InsertCrmLeadsParams{}, fmt.Errorf("crm lead repo: marshal extra profile: %w", err)
		}
		rows.ExtraProfiles = append(rows.ExtraProfiles, string(extra))
		rows.ImportIds = append(rows.ImportIds, uuidParamOpt(l.ImportID()))
		rows.SourceKeys = append(rows.SourceKeys, sourceKeyOf(l))
		rows.ImportKinds = append(rows.ImportKinds, string(l.ImportKind()))
		rows.ConvertedAts = append(rows.ConvertedAts, pgconv.PgTimestamp(l.ConvertedAt()))
		rows.ConvertedByMembershipIds = append(rows.ConvertedByMembershipIds, uuidParamOpt(l.ConvertedByMembershipID()))
		rows.CreatedAts = append(rows.CreatedAts, pgconv.PgRequiredTimestamp(l.CreatedAt()))
		rows.CreatedByMembershipIds = append(rows.CreatedByMembershipIds, uuidParamOpt(l.CreatedByMembershipID()))
		rows.OperatorPersonIds = append(rows.OperatorPersonIds, pgconv.PgUUIDOrNull(l.OperatorPersonID()))
		rows.AssigneeMembershipIds = append(rows.AssigneeMembershipIds, uuidParamOpt(l.AssigneeMembershipID()))
		rows.AssignedAts = append(rows.AssignedAts, pgconv.PgTimestamp(l.AssignedAt()))
		rows.AssignmentVersions = append(rows.AssignmentVersions, l.AssignmentVersion())
		rows.PendingOwnerMobiles = append(rows.PendingOwnerMobiles, l.PendingOwner().Mobile)
		rows.PendingOwnerEmails = append(rows.PendingOwnerEmails, l.PendingOwner().Email)
		rows.LostAts = append(rows.LostAts, pgconv.PgTimestamp(l.LostAt()))
		rows.LostByMembershipIds = append(rows.LostByMembershipIds, uuidParamOpt(l.LostByMembershipID()))
		rows.LostReasons = append(rows.LostReasons, l.LostReason())
		rows.LostReasonCodes = append(rows.LostReasonCodes, l.LostReasonCode().String())
		ranges, err := json.Marshal(nonNil(p.ProductRanges))
		if err != nil {
			return db.InsertCrmLeadsParams{}, fmt.Errorf("crm lead repo: marshal product ranges: %w", err)
		}
		forms, err := json.Marshal(nonNil(p.DosageForms))
		if err != nil {
			return db.InsertCrmLeadsParams{}, fmt.Errorf("crm lead repo: marshal dosage forms: %w", err)
		}
		rows.ProductRanges = append(rows.ProductRanges, string(ranges))
		rows.DosageForms = append(rows.DosageForms, string(forms))
		rows.PendingNotes = append(rows.PendingNotes, l.PendingNote())
		rows.PendingFollowUpAts = append(rows.PendingFollowUpAts, pgconv.PgTimestamp(l.PendingFollowUpAt()))
	}
	return rows, nil
}

// importableLead refuses a lead the chunk statement would not store whole: of another tenant, or with a
// purchase. A customer its import gave to its owner (lane OW) carries an
// assignee, stored with it.
func importableLead(tenantID tenancy.ID, l *crmlead.CrmLead) error {
	switch {
	case l.TenantID() != tenantID:
		return fmt.Errorf("crm lead repo: insert many: a lead of %s in the chunk of %s", l.TenantID(), tenantID)
	case l.SourcePurchaseID() != "":
		return fmt.Errorf("crm lead repo: insert many: lead %s carries what this path does not store", l.ID())
	}
	return nil
}

// ListByPhones satisfies [crmlead.PhoneFinder]: for each of phones some lead of the company holds, the
// oldest such lead, purchased leads included, in one statement (ListLeadsHoldingPhones), joining the
// transaction on ctx when there is one (the import chunk's pre-check sees its own transaction).
func (r *CrmLeadRepository) ListByPhones(ctx context.Context, tenantID tenancy.ID, phones []string) (map[string]crmlead.ID, error) {
	out := map[string]crmlead.ID{}
	wanted := make([]string, 0, len(phones))
	for _, p := range phones {
		if p != "" {
			wanted = append(wanted, p)
		}
	}
	if len(wanted) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: %w", err)
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListLeadsHoldingPhones(ctx, db.ListLeadsHoldingPhonesParams{TenantID: tid, Phones: wanted})
		if err != nil {
			return fmt.Errorf("crm lead repo: list by phones: %w", err)
		}
		for _, row := range rows {
			out[row.Phone] = crmlead.ID(pgconv.UUIDFromPg(row.ID).String())
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return out, run(ctx, tx)
	}
	return out, r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

// ListIDsBySourceKeys satisfies [crmlead.Repository]: the keys among keys that a customer of tenantID
// carries as the key an import landed it under, each with its lead id and import; it joins the
// transaction on ctx when there is one.
func (r *CrmLeadRepository) ListIDsBySourceKeys(ctx context.Context, tenantID tenancy.ID, kind bulkimport.Kind, keys []string) (map[string]crmlead.Keyed, error) {
	out := map[string]crmlead.Keyed{}
	if len(keys) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: %w", err)
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListCrmLeadIDsBySourceKeys(ctx, db.ListCrmLeadIDsBySourceKeysParams{TenantID: tid, ImportKind: string(kind), Keys: keys})
		if err != nil {
			return fmt.Errorf("crm lead repo: ids by source keys: %w", err)
		}
		for _, row := range rows {
			out[row.SourceKey] = crmlead.Keyed{ID: crmlead.ID(pgconv.UUIDFromPg(row.ID).String()), ImportID: pgconv.UUIDFromPg(row.ImportID)}
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return out, run(ctx, tx)
	}
	return out, r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

// nonNil is s, or an empty slice for none: a JSON array, never null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// FilersOf satisfies [crmlead.FilerFinder]; it joins the transaction on ctx when there is one.
func (r *CrmLeadRepository) FilersOf(ctx context.Context, tenantID tenancy.ID, ids []crmlead.ID) (map[crmlead.ID]crmlead.Filer, error) {
	out := map[crmlead.ID]crmlead.Filer{}
	if len(ids) == 0 {
		return out, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm lead repo: %w", err)
	}
	raw := make([]string, len(ids))
	for i, id := range ids {
		raw[i] = id.String()
	}
	leadIDs, err := pgconv.ParseUUIDs("crm lead repo: lead id", raw)
	if err != nil {
		return nil, err
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListCrmLeadFilersByIDs(ctx, db.ListCrmLeadFilersByIDsParams{TenantID: tid, Ids: leadIDs})
		if err != nil {
			return fmt.Errorf("crm lead repo: filers by ids: %w", err)
		}
		for _, row := range rows {
			out[crmlead.ID(pgconv.UUIDFromPg(row.ID).String())] = crmlead.Filer{
				Assignee: uuidStringOrEmpty(row.AssigneeMembershipID), Creator: uuidStringOrEmpty(row.CreatedByMembershipID)}
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return out, run(ctx, tx)
	}
	return out, r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}
