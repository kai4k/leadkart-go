//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func drugLicencesURL(tenantID string) string { return "/api/v1/tenants/" + tenantID + "/drug-licences" }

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

func (f e2eFixture) listLicences(t *testing.T, token, tenantID string) []ports.DrugLicenceDto {
	t.Helper()
	r := f.authedJSON(t, http.MethodGet, drugLicencesURL(tenantID), token, nil)
	require.Equal(t, http.StatusOK, r.status, "%s", r.body)
	var l ports.DrugLicenceListResponse
	require.NoError(t, json.Unmarshal(r.body, &l))
	return l.Items
}

// sendOnceThenReplay sends a write twice under one X-Command-Id: the second answer is the first one replayed.
func (f e2eFixture) sendOnceThenReplay(t *testing.T, method, path, token, commandID string, body any, status int) httpResp {
	t.Helper()
	hdr := map[string]string{"X-Command-Id": commandID}
	first := f.doWithHeaders(t, method, path, token, body, hdr)
	require.Equal(t, status, first.status, "%s %s: %s", method, path, first.body)
	second := f.doWithHeaders(t, method, path, token, body, hdr)
	require.Equal(t, status, second.status, "%s %s replay: %s", method, path, second.body)
	require.Equal(t, "true", second.header.Get("X-Idempotent-Replay"), "%s %s", method, path)
	require.Equal(t, string(first.body), string(second.body))
	return first
}

func TestE2E_DrugLicences_Lifecycle(t *testing.T) {
	t.Parallel()
	f, _ := newFilesFixture(t) // behind the public chain: the replays need the idempotency inbox
	owner := f.registerAndLogin(t, "druglic")
	base := drugLicencesURL(owner.TenantID)
	require.Empty(t, f.listLicences(t, owner.AccessToken, owner.TenantID))

	added := f.sendOnceThenReplay(t, http.MethodPost, base, owner.AccessToken,
		"0190f1e2-0000-7000-8000-0000000d1001", licenceBody("MH-20B-1001", "2099-12-31"), http.StatusCreated)
	var created ports.CreatedDrugLicenceResponse
	require.NoError(t, json.Unmarshal(added.body, &created))
	items := f.listLicences(t, owner.AccessToken, owner.TenantID)
	require.Len(t, items, 1)
	require.Equal(t, created.ID, items[0].ID)
	require.Equal(t, "active", items[0].Status)

	r := f.authedJSON(t, http.MethodPost, base, owner.AccessToken, licenceBody("MH-20B-1001", ""))
	require.Equal(t, http.StatusConflict, r.status, "%s", r.body)
	require.Equal(t, ports.ErrCodeDrugLicenceDuplicate, decodeErrorCode(t, r.body))
	r = f.authedJSON(t, http.MethodPost, base, owner.AccessToken, licenceBody("MH-20B-1002", "2023-01-01"))
	require.Equal(t, http.StatusUnprocessableEntity, r.status, "%s", r.body)
	require.Contains(t, string(r.body), "before_valid_from", "%s", r.body)

	one := base + "/" + created.ID
	edit := licenceBody("MH-20B-1001", "2098-12-31")
	edit["expected_version"] = items[0].Version
	edited := decodeLicence(t, f.sendOnceThenReplay(t, http.MethodPut, one, owner.AccessToken,
		"0190f1e2-0000-7000-8000-0000000d1002", edit, http.StatusOK).body)
	require.Equal(t, "2098-12-31", edited.ValidTo)
	r = f.authedJSON(t, http.MethodPut, one, owner.AccessToken, edit)
	require.Equal(t, http.StatusConflict, r.status, "%s", r.body)
	require.Equal(t, ports.ErrCodeDrugLicenceVersionConflict, decodeErrorCode(t, r.body))

	off := decodeLicence(t, f.sendOnceThenReplay(t, http.MethodPost, one+"/deactivations", owner.AccessToken,
		"0190f1e2-0000-7000-8000-0000000d1003", nil, http.StatusOK).body)
	require.False(t, off.Active)
	require.Equal(t, "inactive", off.Status)
	on := decodeLicence(t, f.sendOnceThenReplay(t, http.MethodPost, one+"/activations", owner.AccessToken,
		"0190f1e2-0000-7000-8000-0000000d1004", nil, http.StatusOK).body)
	require.True(t, on.Active)
	require.Len(t, f.listLicences(t, owner.AccessToken, owner.TenantID), 1)

	r = f.authedJSON(t, http.MethodPost, base+"/0190f1e2-0000-7000-8000-00000000dead/activations", owner.AccessToken, nil)
	require.Equal(t, http.StatusNotFound, r.status, "%s", r.body)
	require.Equal(t, ports.ErrCodeDrugLicenceNotFound, decodeErrorCode(t, r.body))

	// Another company reads none of it.
	other := f.registerAndLogin(t, "druglicb")
	r = f.authedJSON(t, http.MethodGet, base, other.AccessToken, nil)
	require.Equal(t, http.StatusForbidden, r.status, "%s", r.body)
}

// LeadKart staff keep a company's licences as they keep its statutory section, and the licence names
// the staff person as its author.
func TestE2E_DrugLicences_OperatorInScope(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	owner := f.registerAndLogin(t, "druglicop")
	op := f.mintPlatformToken(t, "")

	r := f.authedJSON(t, http.MethodPost, drugLicencesURL(owner.TenantID), op, licenceBody("MH-20B-2001", ""))
	require.Equal(t, http.StatusCreated, r.status, "%s", r.body)
	items := f.listLicences(t, owner.AccessToken, owner.TenantID)
	require.Len(t, items, 1)
	require.Equal(t, "MH-20B-2001", items[0].Number)
}
