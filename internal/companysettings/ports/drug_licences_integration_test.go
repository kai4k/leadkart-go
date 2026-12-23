//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func licenceBody(number, validTo string) map[string]any {
	return map[string]any{
		"forms": []string{"20B", "21B"}, "number": number, "issuing_state_code": "27",
		"valid_from": "2024-01-01", "valid_to": validTo,
	}
}

func decodeLicence(t *testing.T, body []byte) ports.DrugLicenceDto {
	t.Helper()
	var d ports.DrugLicenceDto
	require.NoError(t, json.Unmarshal(body, &d), "%s", body)
	return d
}

func TestHTTP_DrugLicences_Lifecycle(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewFilesFixture(t) // behind the public chain: the replays need the idempotency inbox
	owner := f.RegisterAndLogin(t, "druglic")
	base := hosttest.DrugLicencesURL(owner.TenantID)
	require.Empty(t, f.ListLicences(t, owner.AccessToken, owner.TenantID))

	added := f.SendOnceThenReplay(t, http.MethodPost, base, owner.AccessToken,
		"0190f1e2-0000-7000-8000-0000000d1001", licenceBody("MH-20B-1001", "2099-12-31"), http.StatusCreated)
	var created ports.CreatedDrugLicenceResponse
	require.NoError(t, json.Unmarshal(added.Body, &created))
	items := f.ListLicences(t, owner.AccessToken, owner.TenantID)
	require.Len(t, items, 1)
	require.Equal(t, created.ID, items[0].ID)
	require.Equal(t, "active", items[0].Status)

	r := f.AuthedJSON(t, http.MethodPost, base, owner.AccessToken, licenceBody("MH-20B-1001", ""))
	require.Equal(t, http.StatusConflict, r.Status, "%s", r.Body)
	require.Equal(t, ports.ErrCodeDrugLicenceDuplicate, hosttest.DecodeErrorCode(t, r.Body))
	r = f.AuthedJSON(t, http.MethodPost, base, owner.AccessToken, licenceBody("MH-20B-1002", "2023-01-01"))
	require.Equal(t, http.StatusUnprocessableEntity, r.Status, "%s", r.Body)
	require.Contains(t, string(r.Body), "before_valid_from", "%s", r.Body)

	one := base + "/" + created.ID
	edit := licenceBody("MH-20B-1001", "2098-12-31")
	edit["expected_version"] = items[0].Version
	edited := decodeLicence(t, f.SendOnceThenReplay(t, http.MethodPut, one, owner.AccessToken,
		"0190f1e2-0000-7000-8000-0000000d1002", edit, http.StatusOK).Body)
	require.Equal(t, "2098-12-31", edited.ValidTo)
	r = f.AuthedJSON(t, http.MethodPut, one, owner.AccessToken, edit)
	require.Equal(t, http.StatusConflict, r.Status, "%s", r.Body)
	require.Equal(t, ports.ErrCodeDrugLicenceVersionConflict, hosttest.DecodeErrorCode(t, r.Body))

	off := decodeLicence(t, f.SendOnceThenReplay(t, http.MethodPost, one+"/deactivations", owner.AccessToken,
		"0190f1e2-0000-7000-8000-0000000d1003", nil, http.StatusOK).Body)
	require.False(t, off.Active)
	require.Equal(t, "inactive", off.Status)
	on := decodeLicence(t, f.SendOnceThenReplay(t, http.MethodPost, one+"/activations", owner.AccessToken,
		"0190f1e2-0000-7000-8000-0000000d1004", nil, http.StatusOK).Body)
	require.True(t, on.Active)
	require.Len(t, f.ListLicences(t, owner.AccessToken, owner.TenantID), 1)

	r = f.AuthedJSON(t, http.MethodPost, base+"/0190f1e2-0000-7000-8000-00000000dead/activations", owner.AccessToken, nil)
	require.Equal(t, http.StatusNotFound, r.Status, "%s", r.Body)
	require.Equal(t, ports.ErrCodeDrugLicenceNotFound, hosttest.DecodeErrorCode(t, r.Body))

	// Another company reads none of it.
	other := f.RegisterAndLogin(t, "druglicb")
	r = f.AuthedJSON(t, http.MethodGet, base, other.AccessToken, nil)
	require.Equal(t, http.StatusForbidden, r.Status, "%s", r.Body)
}

// LeadKart staff keep a company's licences as they keep its statutory section, and the licence names
// the staff person as its author.
func TestHTTP_DrugLicences_OperatorInScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "druglicop")
	op := f.MintPlatformToken(t, "")

	r := f.AuthedJSON(t, http.MethodPost, hosttest.DrugLicencesURL(owner.TenantID), op, licenceBody("MH-20B-2001", ""))
	require.Equal(t, http.StatusCreated, r.Status, "%s", r.Body)
	items := f.ListLicences(t, owner.AccessToken, owner.TenantID)
	require.Len(t, items, 1)
	require.Equal(t, "MH-20B-2001", items[0].Number)
}
