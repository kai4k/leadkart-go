//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — seeds leads with their projection columns (last_contacted_at,
// next_follow_up_at) set directly; the events that fill them in production are tested in
// lead_projection_integration_test.go.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Every filter returns exactly the leads it names, under the default sort, in one company beside another's
// leads that match everything.
func TestListLeads_FiltersReturnExactlyTheirRows(t *testing.T) {
	pool := crmRepoFixture(t)
	ctx := t.Context()
	repo := adapters.NewCrmLeadRepository(pool, pg.NewTransactor(pool))
	tid, other := uuid.New(), uuid.New()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(ctx) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "crm.crm_leads", Where: "tenant_id = ANY($1)", Args: []any{[]uuid.UUID{tid, other}}})

	day := func(d int) time.Time { return time.Date(2026, 12, d, 6, 0, 0, 0, time.UTC) }
	alice, bob := uuid.New(), uuid.New()
	type seed struct {
		name, stage, temp, city, district, state, pin, phone, gstin string
		created                                                     time.Time
		contacted, followUp                                         *time.Time
		assignee                                                    *uuid.UUID
		gst                                                         bool
	}
	at := func(d int) *time.Time { x := day(d); return &x }
	book := []seed{
		{"Anil", "new", "hot", "Pune", "Pune", "27", "411001", "+919800000001", "27AAPFU0939F1ZV", day(1), at(10), at(20), &alice, true},
		{"Bina", "contacted", "warm", "  mumbai ", "Mumbai", "27", "400001", "+919800000002", "", day(2), nil, nil, &bob, false},
		{"Chetan", "converted", "cold", "Delhi", "Delhi", "07", "110001", "+919811110003", "07AAAAA0000A1Z5", day(3), at(5), at(25), nil, true},
		{"Dev", "new", "hot", "PUNE", "Pune", "27", "411002", "+919800000004", "", day(4), nil, nil, &alice, false},
		{"Esha", "lost", "dead", "Jaipur", "Jaipur", "08", "302001", "+919800000005", "", day(5), at(15), at(18), nil, false},
	}
	for _, tc := range []uuid.UUID{tid, other} {
		for _, s := range book {
			name := s.name
			if tc == other {
				name = "Other " + s.name
			}
			conv := any(nil)
			if s.stage == "converted" {
				conv = day(3)
			}
			_, err := owner.Exec(ctx, `INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, city, district, state_code,
					pincode, gstin, has_gst, created_at, last_contacted_at, next_follow_up_at, assignee_membership_id, converted_at)
				VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), $9, NULLIF($10, ''), $11, $12, $13, $14, $15, $16)`,
				tc, s.stage, s.temp, name, s.phone, s.city, s.district, s.state, s.pin, s.gstin, s.gst, s.created, s.contacted, s.followUp, s.assignee, conv)
			require.NoError(t, err, name)
		}
	}
	tctx := withTenantCtxFromString(ctx, tid.String())

	end := func(d int) *time.Time { x := day(d).Add(24 * time.Hour); return &x }
	cases := []struct {
		name   string
		filter crmlead.ListFilter
		want   []string // newest first
	}{
		{"no filter", crmlead.ListFilter{}, []string{"Esha", "Dev", "Chetan", "Bina", "Anil"}},
		{"stages", crmlead.ListFilter{Stages: []crmlead.Stage{crmlead.StageNew, crmlead.StageLost}}, []string{"Esha", "Dev", "Anil"}},
		{"temperatures", crmlead.ListFilter{Temperatures: []crmlead.Temperature{crmlead.TemperatureHot}}, []string{"Dev", "Anil"}},
		{"city ignores case and padding", crmlead.ListFilter{Cities: []string{"pune", "mumbai"}}, []string{"Dev", "Bina", "Anil"}},
		{"state", crmlead.ListFilter{States: []string{"27"}}, []string{"Dev", "Bina", "Anil"}},
		{"pincode", crmlead.ListFilter{Pincodes: []string{"110001", "302001"}}, []string{"Esha", "Chetan"}},
		{"name prefix", crmlead.ListFilter{NameQuery: "b"}, []string{"Bina"}},
		{"name prefix ignores case and padding", crmlead.ListFilter{NameQuery: "  DE "}, []string{"Dev"}},
		{"a percent is a character, not a wildcard", crmlead.ListFilter{NameQuery: "%"}, []string{}},
		{"an underscore is a character, not a wildcard", crmlead.ListFilter{NameQuery: "_ina"}, []string{}},
		{"a name is a prefix, not a part", crmlead.ListFilter{NameQuery: "ina"}, []string{}},
		{"phone exact", crmlead.ListFilter{PhoneExact: "9811110003"}, []string{"Chetan"}},
		{"phone prefix", crmlead.ListFilter{PhonePrefix: "98000000"}, []string{"Esha", "Dev", "Bina", "Anil"}},
		{"gstin", crmlead.ListFilter{GSTIN: "07AAAAA0000A1Z5"}, []string{"Chetan"}},
		{"created range", crmlead.ListFilter{Created: crmlead.TimeRange{From: at(2), To: end(3)}}, []string{"Chetan", "Bina"}},
		{"converted range", crmlead.ListFilter{Converted: crmlead.TimeRange{From: at(3), To: end(3)}}, []string{"Chetan"}},
		{"last contacted range", crmlead.ListFilter{LastContacted: crmlead.TimeRange{From: at(10), To: end(15)}}, []string{"Esha", "Anil"}},
		{"not contacted since: never, or before", crmlead.ListFilter{NotContactedSince: at(8)}, []string{"Dev", "Chetan", "Bina"}},
		{"follow-up range", crmlead.ListFilter{FollowUp: crmlead.TimeRange{From: at(18), To: end(20)}}, []string{"Esha", "Anil"}},
		{"no follow-up", crmlead.ListFilter{NoFollowUp: true}, []string{"Dev", "Bina"}},
		{"has gst", crmlead.ListFilter{HasGST: true}, []string{"Chetan", "Anil"}},
		{"one owner", crmlead.ListFilter{Owner: crmlead.OwnerFilter{Restricted: true, Members: []string{alice.String()}}}, []string{"Dev", "Anil"}},
		{"owner or pool", crmlead.ListFilter{Owner: crmlead.OwnerFilter{Restricted: true, Members: []string{bob.String()}, Pool: true}}, []string{"Esha", "Chetan", "Bina"}},
		{"the pool alone", crmlead.ListFilter{Owner: crmlead.OwnerFilter{Restricted: true, Pool: true}}, []string{"Esha", "Chetan"}},
		{"filters AND", crmlead.ListFilter{Cities: []string{"pune"}, Stages: []crmlead.Stage{crmlead.StageNew}, HasGST: true}, []string{"Anil"}},
	}
	sort := listquery.Sort{Key: "created", Dir: listquery.Desc}
	for _, tc := range cases {
		// arch-test:serial — the give-back vacuums the shared tables from a cleanup, so this test has to finish in Phase 1, not beside the package's parallel tests
		t.Run(tc.name, func(t *testing.T) {
			page, err := repo.ListSorted(tctx, tenant.ID(tid.String()), tc.filter, sort, pagination.Cursor{}, 50)
			require.NoError(t, err)
			got := make([]string, 0, len(page.Items))
			for _, l := range page.Items {
				got = append(got, l.Lead.Profile().ContactName)
			}
			require.Equal(t, tc.want, got)
		})
	}
}
