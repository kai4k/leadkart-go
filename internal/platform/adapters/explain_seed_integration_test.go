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

// bulkLeadStatements copy the one real contact and the one real lead n times: a tenth of the leads unlisted, three tenths
// sold out, the rest with slots; prices, times, states and ranks spread.
func bulkLeadStatements(n int) []string {
	return []string{
		fmt.Sprintf(`INSERT INTO platform.unverified_contacts
		   SELECT (jsonb_populate_record(NULL::platform.unverified_contacts, to_jsonb(t) ||
		     jsonb_build_object('id', md5('c-' || g)::uuid, 'mobile_e164', '+9199' || lpad(g::text, 8, '0')))).*
		   FROM platform.unverified_contacts t, generate_series(1, %d) g
		   WHERE t.id = (SELECT id FROM platform.unverified_contacts ORDER BY created_at LIMIT 1)`, n),
		fmt.Sprintf(`INSERT INTO platform.platform_leads
		   SELECT (jsonb_populate_record(NULL::platform.platform_leads, to_jsonb(t) || jsonb_build_object(
		     'id', md5('l-' || g)::uuid, 'source_contact_id', md5('c-' || g)::uuid,
		     'mobile_e164', '+9199' || lpad(g::text, 8, '0'), 'phone_key', NULL,
		     'listing_state', CASE WHEN g %% 10 = 0 THEN 'unlisted' ELSE 'listed' END,
		     'sale_limit', 3, 'purchase_count', CASE WHEN g %% 10 BETWEEN 1 AND 3 THEN 3 ELSE g %% 3 END,
		     'current_price_paisa', 20000 + (g * 37) %% 90000, 'order_value_rank', g %% 5,
		     'last_verified_at', timestamptz '2026-06-01' - (g || ' minutes')::interval,
		     'state_geo', (ARRAY['Maharashtra','Goa','Gujarat','Kerala','Punjab','Delhi'])[1 + g %% 6],
		     'city', (ARRAY['Pune','Panaji','Surat','Kochi','Amritsar','Delhi'])[1 + g %% 6],
		     'search_tokens', jsonb_build_array((ARRAY['pune','panaji','surat','kochi','amritsar','delhi'])[1 + g %% 6])))).*
		   FROM platform.platform_leads t, generate_series(1, %d) g
		   WHERE t.id = (SELECT id FROM platform.platform_leads ORDER BY created_at LIMIT 1)`, n),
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
