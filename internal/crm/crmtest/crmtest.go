// Package crmtest holds CRM fixtures for tests in other packages.
//
// It exists so that a test never writes SQL. A fixture goes through the same
// generated query the production repository uses ([db.Queries.InsertCrmLead]),
// inside the same tenant-scoped transaction
// ([pg.Transactor.WithinTxPgxTenant]) that production writes use — so a fixture
// cannot drift from the column list, cannot miss a NOT NULL or a CHECK the
// schema grew later, and cannot seed a row shape the application could not
// itself produce. The raw-SQL gate counts sites in this package like any other
// (see internal/architecture/test_parity_arch_test.go), so this is a visible,
// enumerated home for fixtures rather than somewhere SQL can hide.
package crmtest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// Lead is one crm.crm_leads fixture. The zero value of every optional field is
// the schema default; ID, TenantID and Name are required and are filled by
// [SeedLeads] when left blank.
type Lead struct {
	ID       string // crm_leads.id
	TenantID string // owning company

	// Identity — Name is the only business-required one.
	Name      string // contact_name (1..200 chars)
	Phone     string // phone_e164, e.g. "+919800000001"; blank = none
	StateCode string // state_code, e.g. "27"; blank = none

	Stage       string // default "new"
	Temperature string // default "warm"

	// Assignment. Assignee is a membership id in the same company.
	Assignee   string
	AssignedAt time.Time

	// Import provenance. Setting Import marks the lead as imported by a
	// customer-import run: ImportKind and OperatorPersonID are then filled
	// with the same defaults the import path writes.
	Import           string
	ImportKind       string
	OperatorPersonID string
	SourceKey        string

	// Customer details — what an imported customer carries.
	ContactPerson      string
	Email              string
	PAN                string
	AddressLine1       string
	AddressLine2       string
	City               string
	District           string
	Pincode            string
	GSTIN              string
	DrugLicenceNumbers string

	ProductRanges []string
	DosageForms   []string

	CreatedAt time.Time
}

// SeedLeads writes one row per fixture, each in its own tenant-scoped
// transaction, and registers nothing: the test's clone database is dropped when it ends.
func SeedLeads(ctx context.Context, t testing.TB, pool *pgxpool.Pool, leads ...Lead) {
	t.Helper()
	tx := pg.NewTransactor(pool)
	for _, l := range leads {
		l := normalise(l)
		require.NoError(t, tx.WithinTxPgxTenant(ctx, tenancy.ID(l.TenantID), func(ctx context.Context, q pgx.Tx) error {
			return InsertLead(ctx, q, l)
		}))
	}
}

// InsertLead writes one fixture on a caller-supplied transaction. It is for the
// tests that must drive the transaction themselves — a row-level-security gate
// asserting that a write across companies is refused has to run inside the
// company's session, and there is no other way to reach that state.
func InsertLead(ctx context.Context, q pgx.Tx, l Lead) error {
	l = normalise(l)
	params, err := insertParams(l)
	if err != nil {
		return err
	}
	return db.New(q).InsertCrmLead(ctx, params)
}

// MarkConverted moves a seeded lead to the converted stage through the shipped
// queries' read-modify-write shape: GetCrmLeadByIDForUpdate takes the row lock,
// UpdateCrmLead persists the state with the row's own assignment_version
// carried across — the same shape the convert command produces.
//
// It exists because the create path cannot produce a converted lead:
// [db.InsertCrmLeadParams] has no converted_at, conversion being a state change
// the command owns. Copying the loaded row column for column keeps the fixture
// honest — a column added to the table shows up here as a compile error rather
// than as a silently dropped value.
func MarkConverted(ctx context.Context, t testing.TB, pool *pgxpool.Pool, tenantID tenancy.ID, leadID, convertedBy string) {
	t.Helper()
	id, err := pgconv.ParseUUID("lead id", leadID)
	require.NoError(t, err)
	by, err := optionalUUID(convertedBy)
	require.NoError(t, err)
	require.NoError(t, pg.NewTransactor(pool).WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, q pgx.Tx) error {
		queries := db.New(q)
		row, err := queries.GetCrmLeadByIDForUpdate(ctx, id)
		if err != nil {
			return err
		}
		return queries.UpdateCrmLead(ctx, db.UpdateCrmLeadParams{
			Tags:                         row.Tags,
			CustomFields:                 row.CustomFields,
			ID:                           row.ID,
			Stage:                        crmlead.StageConverted.String(),
			Temperature:                  row.Temperature,
			AssigneeMembershipID:         row.AssigneeMembershipID,
			AssignedAt:                   row.AssignedAt,
			ConvertedAt:                  pgconv.PgRequiredTimestamp(time.Now()),
			ConvertedByMembershipID:      by,
			LostAt:                       row.LostAt,
			LostByMembershipID:           row.LostByMembershipID,
			LostReason:                   row.LostReason,
			LostReasonCode:               row.LostReasonCode,
			ExtraProfile:                 row.ExtraProfile,
			ContactName:                  row.ContactName,
			PhoneE164:                    row.PhoneE164,
			City:                         row.City,
			District:                     row.District,
			StateCode:                    row.StateCode,
			Pincode:                      row.Pincode,
			BusinessType:                 row.BusinessType,
			MedicineSystem:               row.MedicineSystem,
			OrderValue:                   row.OrderValue,
			BuyTimeline:                  row.BuyTimeline,
			HasDrugLicence:               row.HasDrugLicence,
			HasGst:                       row.HasGst,
			GstVerified:                  row.GstVerified,
			ProductRanges:                row.ProductRanges,
			DosageForms:                  row.DosageForms,
			AssignmentVersion:            row.AssignmentVersion,
			ProfileUpdatedAt:             row.ProfileUpdatedAt,
			ProfileUpdatedByMembershipID: row.ProfileUpdatedByMembershipID,
			Gstin:                        row.Gstin,
			AddressLine1:                 row.AddressLine1,
			AddressLine2:                 row.AddressLine2,
			DrugLicenceNumbers:           row.DrugLicenceNumbers,
			ContactPerson:                row.ContactPerson,
			PendingOwnerMobile:           row.PendingOwnerMobile,
			PendingOwnerEmail:            row.PendingOwnerEmail,
		})
	}), "crmtest.MarkConverted(%s)", leadID)
}

// normalise fills the ids and the column defaults a fixture may leave blank.
func normalise(l Lead) Lead {
	if l.ID == "" {
		l.ID = ids.NewV7().String()
	}
	if l.Stage == "" {
		l.Stage = crmlead.StageNew.String()
	}
	if l.Temperature == "" {
		l.Temperature = crmlead.TemperatureWarm.String()
	}
	if l.CreatedAt.IsZero() {
		l.CreatedAt = time.Now()
	}
	if l.Import != "" {
		if l.ImportKind == "" {
			l.ImportKind = string(bulkimport.KindCustomers)
		}
		if l.OperatorPersonID == "" {
			l.OperatorPersonID = ids.NewV7().String()
		}
	}
	return l
}

// insertParams maps the fixture onto the shipped query's parameter struct —
// every column the create path sets, in the shape the create path sets it.
func insertParams(l Lead) (db.InsertCrmLeadParams, error) {
	leadID, err := pgconv.ParseUUID("lead id", l.ID)
	if err != nil {
		return db.InsertCrmLeadParams{}, err
	}
	tenantID, err := pgconv.ParseUUID("tenant id", l.TenantID)
	if err != nil {
		return db.InsertCrmLeadParams{}, err
	}
	assignee, err := optionalUUID(l.Assignee)
	if err != nil {
		return db.InsertCrmLeadParams{}, err
	}
	importID, err := optionalUUID(l.Import)
	if err != nil {
		return db.InsertCrmLeadParams{}, err
	}
	operator, err := optionalUUID(l.OperatorPersonID)
	if err != nil {
		return db.InsertCrmLeadParams{}, err
	}
	extra, err := json.Marshal(crmlead.ExtraProfile{
		PanNumber: l.PAN,
		HasPan:    l.PAN != "",
		Email:     l.Email,
	})
	if err != nil {
		return db.InsertCrmLeadParams{}, err
	}
	return db.InsertCrmLeadParams{
		ID:                   leadID,
		TenantID:             tenantID,
		Stage:                l.Stage,
		Temperature:          l.Temperature,
		ContactName:          l.Name,
		PhoneE164:            pgconv.ZeroToNil(l.Phone),
		StateCode:            pgconv.ZeroToNil(l.StateCode),
		City:                 l.City,
		District:             l.District,
		Pincode:              l.Pincode,
		ProductRanges:        notNil(l.ProductRanges),
		Tags:                 []string{},
		CustomFields:         []byte("{}"),
		DosageForms:          notNil(l.DosageForms),
		ExtraProfile:         extra,
		AssigneeMembershipID: assignee,
		AssignedAt:           pgconv.PgTimestamp(l.AssignedAt),
		CreatedAt:            pgconv.PgRequiredTimestamp(l.CreatedAt),
		Gstin:                pgconv.ZeroToNil(l.GSTIN),
		AddressLine1:         pgconv.ZeroToNil(l.AddressLine1),
		AddressLine2:         pgconv.ZeroToNil(l.AddressLine2),
		DrugLicenceNumbers:   pgconv.ZeroToNil(l.DrugLicenceNumbers),
		ContactPerson:        pgconv.ZeroToNil(l.ContactPerson),
		ImportID:             importID,
		SourceKey:            pgconv.ZeroToNil(l.SourceKey),
		ImportKind:           pgconv.ZeroToNil(l.ImportKind),
		OperatorPersonID:     operator,
	}, nil
}

// notNil turns a nil slice into the empty one the columns hold: the schema
// declares them NOT NULL, so "no ranges" is `{}`, not NULL.
func notNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// optionalUUID parses an id that the schema allows to be absent; blank is NULL,
// and a malformed id is an error rather than a silently NULL column.
func optionalUUID(s string) (pgtype.UUID, error) {
	if s == "" {
		return pgconv.PgUUIDOrNull(uuid.Nil), nil
	}
	return pgconv.ParseUUID("optional id", s)
}
