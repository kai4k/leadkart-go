//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn timeouts bound execution.
// arch-test:raw-sql-justified — bulk seeds for the plan gates, copied from one real row each as the schema owner, for
//   realistic statistics; the repositories write one row at a time.

package adapters_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

// ownerConn is a connection as the schema owner, closed with the test.
func ownerConn(t *testing.T) *pgx.Conn {
	t.Helper()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	return owner
}

// contactCopyColumns are the columns of a contact a bulk copy writes: every one but the generated name and city keys, which Postgres
// computes.
const contactCopyColumns = `id, state, rejection_reason, rejection_reason_code, busy_callback_at, busy_callback_end_at, platform_lead_id, contact_name, mobile_e164, email,
	pincode, city, district, state_geo, street, has_drug_licence, has_gst, gst_number, has_pan, pan_number, business_type, medicine_system,
	product_ranges, dosage_forms, order_value, buy_timeline, created_at, created_by_membership_id, verified_at, verified_by_membership_id,
	rejected_at, rejected_by_membership_id`

// bulkLeadStatements copy the one real contact and the one real lead n times: a tenth of the leads unlisted, three tenths
// sold out, the rest with slots; prices, times, states, ranks, sale limits (an eighth exclusive, a quarter of five slots) and
// every browse filter's column spread, so a filter always reaches rows and the planner sees the statistics a real table gives it.
func bulkLeadStatements(n int) []string {
	return []string{
		fmt.Sprintf(`INSERT INTO platform.unverified_contacts (%s)
		   SELECT %s FROM (SELECT (jsonb_populate_record(NULL::platform.unverified_contacts, to_jsonb(t) ||
		     jsonb_build_object('id', md5('c-' || g)::uuid, 'mobile_e164', '+9199' || lpad(g::text, 8, '0')))).*
		   FROM platform.unverified_contacts t, generate_series(1, %d) g
		   WHERE t.id = (SELECT id FROM platform.unverified_contacts ORDER BY created_at LIMIT 1)) c`, contactCopyColumns, contactCopyColumns, n),
		fmt.Sprintf(`INSERT INTO platform.platform_leads (%s)
		   SELECT %s FROM (SELECT (jsonb_populate_record(NULL::platform.platform_leads, to_jsonb(t) || jsonb_build_object(
		     'id', md5('l-' || g)::uuid, 'source_contact_id', md5('c-' || g)::uuid,
		     'mobile_e164', '+9199' || lpad(g::text, 8, '0'), 'phone_key', NULL,
		     'listing_state', CASE WHEN g %% 10 = 0 THEN 'unlisted' ELSE 'listed' END,
		     'sale_limit', CASE g %% 8 WHEN 0 THEN 1 WHEN 1 THEN 5 WHEN 2 THEN 5 ELSE 3 END,
		     'purchase_count', CASE WHEN g %% 10 BETWEEN 1 AND 3 THEN (CASE g %% 8 WHEN 0 THEN 1 WHEN 1 THEN 5 WHEN 2 THEN 5 ELSE 3 END)
		                            WHEN g %% 8 = 0 THEN 0 ELSE g %% 3 END,
		     'current_price_paisa', 20000 + (g * 37) %% 90000, 'order_value_rank', g %% 5,
		     'last_verified_at', timestamptz '2026-06-01' - ((g * 13) || ' minutes')::interval,
		     'state_geo', (ARRAY['Maharashtra','Goa','Gujarat','Kerala','Punjab','Delhi'])[1 + g %% 6],
		     'city', (ARRAY['Pune','Panaji','Surat','Kochi','Amritsar','Delhi'])[1 + g %% 6],
		     'district', (ARRAY['Pune','North Goa','Surat','Ernakulam','Amritsar','New Delhi'])[1 + g %% 6],
		     'pincode', (ARRAY['411','403','395','682','143','110'])[1 + g %% 6] || lpad((g %% 1000)::text, 3, '0'),
		     'business_type', CASE WHEN g %% 4 = 0 THEN 'ThirdParty' ELSE 'PCD' END,
		     'medicine_system', CASE WHEN g %% 5 = 0 THEN 'Ayurvedic' ELSE 'Allopathic' END,
		     'order_value', (ARRAY['Below5000','Upto25000','Upto50000','Above50000'])[1 + g %% 4],
		     'buy_timeline', (ARRAY['WithinWeek','Within15Days','WithinMonth'])[1 + g %% 3],
		     'tier', (ARRAY['standard','standard','standard','priority','premium'])[1 + g %% 5],
		     'product_ranges', jsonb_build_array((ARRAY['Antibiotics','Cardiac','Diabetic','Derma'])[1 + g %% 4]),
		     'dosage_forms', jsonb_build_array((ARRAY['Tablet','Capsule','Syrup'])[1 + g %% 3]),
		     'has_drug_licence', g %% 3 <> 0, 'has_gst', g %% 2 = 0, 'gst_verified', g %% 4 = 0,
		     'search_tokens', jsonb_build_array((ARRAY['pune','panaji','surat','kochi','amritsar','delhi'])[1 + g %% 6],
		                                        (ARRAY['antibiotics','cardiac','diabetic','derma'])[1 + g %% 4])))).*
		   FROM platform.platform_leads t, generate_series(1, %d) g
		   WHERE t.id = (SELECT id FROM platform.platform_leads ORDER BY created_at LIMIT 1)) c`, leadCopyColumns, leadCopyColumns, n),
	}
}

// execAll runs each statement as the owner, passing arg to the ones that use $1.
func execAll(t *testing.T, owner *pgx.Conn, arg string, stmts ...string) {
	t.Helper()
	for _, stmt := range stmts {
		var args []any
		if arg != "" && containsDollarOne(stmt) {
			args = append(args, arg)
		}
		if _, err := owner.Exec(t.Context(), stmt, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
}

func containsDollarOne(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '$' && s[i+1] == '1' {
			return true
		}
	}
	return false
}

// leadCopyColumns are the columns of a lead a bulk copy writes: every one but the generated slots left, which Postgres computes.
const leadCopyColumns = `id, source_contact_id, contact_name, mobile_e164, email, pincode, city, district, state_geo, street, has_drug_licence, has_gst,
	gst_number, gst_verified, has_pan, pan_number, business_type, medicine_system, product_ranges, dosage_forms, order_value, buy_timeline,
	verified_at, verified_by_membership_id, created_at, tier, sale_limit, listing_state, base_price_paisa, price_override_paisa, purchase_count,
	current_price_paisa, order_value_rank, last_verified_at, verified_via, consent_at, consent_asked_by, public_note, unlisted_reason, phone_key,
	search_tokens, version, masked_name, masked_pincode, dnc_version, dnc_on`
