package ports

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// importedCustomer adds a customer a workbook import created, with no phone, to the world.
func (w *accessWorld) importedCustomer(t *testing.T) *crmlead.CrmLead {
	t.Helper()
	l, err := crmlead.NewImported(crmlead.ID(uuid.NewString()), tenant.ID(w.tenantID),
		crmlead.Profile{ContactName: "Sharma Medicals", City: "Pune", GSTIN: "27ABCDE1234F1Z5", AddressLine1: "Shop 4"},
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: "C1"}, w.owner, uuid.Nil, time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.NoError(t, w.leads.Add(t.Context(), l))
	return l
}

func TestLogCall_LeadWithoutPhoneIsMissingField(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	l := w.importedCustomer(t)
	c := w.claims(w.owner, permission.IdentityPermissions.Crm.Leads.ReadAll)
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), c), http.MethodPost, "/", strings.NewReader(`{"outcome":"connected"}`))
	r.SetPathValue("leadId", l.ID().String())
	rec := httptest.NewRecorder()
	handleLogCall(silentLog(), w.app).ServeHTTP(rec, r)

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	var body struct {
		Error   string         `json:"error"`
		Missing map[string]any `json:"missing"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "missing_field", body.Error)
	require.Equal(t, map[string]any{"kind": "customer", "record_id": l.ID().String(), "record_name": "Sharma Medicals",
		"field": "phone", "action": "calling"}, body.Missing)
}

func TestLeadDto_SourceImportedAndMissingFields(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	l := w.importedCustomer(t)
	c := w.claims(w.owner, permission.IdentityPermissions.Crm.Leads.ReadAll)
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), c), http.MethodGet, "/", nil)
	r.SetPathValue("leadId", l.ID().String())
	rec := httptest.NewRecorder()
	handleGetLead(silentLog(), w.app).ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "imported", got["source"])
	require.Equal(t, l.ImportID(), got["import_id"])
	require.Nil(t, got["phone_e164"], "an imported customer may have no phone")
	require.Contains(t, got, "phone_e164")
	require.Equal(t, "27ABCDE1234F1Z5", got["gstin"])
	require.Equal(t, "Shop 4", got["address_line1"])
	require.Equal(t, true, got["incomplete"])
	require.Equal(t, []any{
		map[string]any{"field": "phone", "blocks": []any{"calling"}},
		map[string]any{"field": "pincode", "blocks": []any{"dispatch"}},
		map[string]any{"field": "state_code", "blocks": []any{"quoting", "invoicing"}},
		map[string]any{"field": "owner", "blocks": []any{}},
	}, got["missing_fields"])
}

// Review t4 I1: a prospect names the gaps its actions enforce, at any stage (dispatch refuses a lead
// without an address or a pincode, quoting and invoicing one without a state).
func TestLeadDto_AProspectNamesTheGapsItsActionsEnforce(t *testing.T) {
	t.Parallel()
	w := newAccessWorld(t)
	r := httptest.NewRequestWithContext(h8Ctx(t.Context(), w.claims(w.owner)), http.MethodGet, "/", nil)
	r.SetPathValue("leadId", w.leadID)
	rec := httptest.NewRecorder()
	handleGetLead(silentLog(), w.app).ServeHTTP(rec, r)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "+919812345678", got["phone_e164"])
	require.Equal(t, true, got["incomplete"])
	require.Equal(t, []any{
		map[string]any{"field": "pincode", "blocks": []any{"dispatch"}},
		map[string]any{"field": "address", "blocks": []any{"dispatch"}},
		map[string]any{"field": "state_code", "blocks": []any{"quoting", "invoicing"}},
	}, got["missing_fields"])
}
