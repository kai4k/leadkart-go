//go:build integration

// arch-test:no-timeout-needed — newE2EFixture / newFilesFixture bound the start of Postgres;
// per-request HTTP uses t.Context().

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
)

// e2eStockedBatch adds a batch holding qty received units and answers its id.
func e2eStockedBatch(t *testing.T, f e2eFixture, tok, productID, number string, qty int) string {
	t.Helper()
	r := invAddBatch(t, f, tok, productID, number, time.Now().UTC().AddDate(1, 0, 0), map[string]any{"initial_quantity": qty})
	require.Equal(t, http.StatusCreated, r.status, "%s", r.body)
	id, _ := invObj(t, r.body)["batch_id"].(string)
	require.NotEmpty(t, id, "%s", r.body)
	return id
}

func e2eBatch(t *testing.T, f e2eFixture, tok, batchID string) map[string]any {
	t.Helper()
	r := f.authedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil)
	require.Equal(t, http.StatusOK, r.status, "%s", r.body)
	return invObj(t, r.body)
}

func TestE2E_BatchCorrection_BeforeAndAfterUse(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tok := f.registerAndLogin(t, "batchcorr").AccessToken
	p := invCreateProduct(t, f, tok, "CORR-1", nil)
	id := e2eStockedBatch(t, f, tok, p, "B-TYPO", 10)
	e2eStockedBatch(t, f, tok, p, "B-OTHER", 1)
	url := "/api/v1/inventory/batches/" + id + "/corrections"
	before := e2eBatch(t, f, tok, id)
	require.Equal(t, false, before["committed"])
	require.Nil(t, before["replaced_by_batch_id"])
	require.Nil(t, before["rebatch_in_transit"])

	r := f.authedJSON(t, http.MethodPost, url, tok, map[string]any{"reason": "typed wrong", "batch_number": "B-RIGHT", "mrp_paise": 26000})
	require.Equal(t, http.StatusOK, r.status, "%s", r.body)
	after := invObj(t, r.body)
	require.Equal(t, "B-RIGHT", after["batch_number"])
	require.EqualValues(t, 26000, after["mrp_paise"])
	require.Equal(t, before["expiry_month"], after["expiry_month"])
	require.Equal(t, before["manufacturer_name"], after["manufacturer_name"])
	require.EqualValues(t, 10, after["quantity_on_hand"])
	require.Equal(t, after, e2eBatch(t, f, tok, id))

	refused := func(body map[string]any, status int, code string) {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, url, tok, body)
		require.Equal(t, status, r.status, "%v: %s", body, r.body)
		require.Equal(t, code, decodeErrorCode(t, r.body), "%v", body)
	}
	refused(map[string]any{"reason": "x", "batch_number": "B-OTHER"}, http.StatusConflict, "batch_number_taken")
	refused(map[string]any{"reason": "x", "batch_number": "B-RIGHT"}, http.StatusUnprocessableEntity, "nothing_to_correct")
	refused(map[string]any{"batch_number": "B-NEW"}, http.StatusUnprocessableEntity, "validation_failed")
	require.Equal(t, after, e2eBatch(t, f, tok, id), "a refusal writes nothing")

	// Another company's batch is not there, whatever the body says.
	other := f.registerAndLogin(t, "batchcorr2").AccessToken
	r = f.authedJSON(t, http.MethodPost, url, other, map[string]any{"reason": "x"})
	require.Equal(t, http.StatusNotFound, r.status, "%s", r.body)

	r = invMove(t, f, tok, id, "outbound", 1)
	require.Equal(t, http.StatusCreated, r.status, "%s", r.body)
	require.Equal(t, true, e2eBatch(t, f, tok, id)["committed"])
	refused(map[string]any{"reason": "late", "mrp_paise": 27000}, http.StatusConflict, "batch_committed")
}

func TestE2E_BatchCorrection_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f, _ := newFilesFixture(t) // behind the public chain: the replays need the idempotency inbox
	admin := f.registerAndLogin(t, "batchreplay")
	tok := admin.AccessToken
	p := invCreateProduct(t, f, tok, "CORR-2", nil)
	id := e2eStockedBatch(t, f, tok, p, "B-ONE", 5)
	version, _ := e2eBatch(t, f, tok, id)["version"].(float64)

	first := f.sendOnceThenReplay(t, http.MethodPost, "/api/v1/inventory/batches/"+id+"/corrections", tok,
		"0190f1e2-0000-7000-8000-0000000d5001", map[string]any{"reason": "typed wrong", "batch_number": "B-TWO"}, http.StatusOK)
	require.Equal(t, "B-TWO", invObj(t, first.body)["batch_number"])
	require.EqualValues(t, version+1, e2eBatch(t, f, tok, id)["version"])
	requireOneCorrectionEvent(t, f.Pool, "inventory.batch_corrected.v1", "batch_id", id, admin.MembershipID, "batch_number")
}

func TestE2E_ProductCorrection_AndOwnBrand(t *testing.T) {
	t.Parallel()
	f, _ := newFilesFixture(t) // behind the public chain: the replay needs the idempotency inbox
	admin := f.registerAndLogin(t, "productcorr")
	tok := admin.AccessToken
	id := invCreateProduct(t, f, tok, "PCORR-1", nil)
	url := "/api/v1/inventory/products/" + id + "/corrections"
	before := invGetProduct(t, f, tok, id)

	first := f.sendOnceThenReplay(t, http.MethodPost, url, tok, "0190f1e2-0000-7000-8000-0000000d7001",
		map[string]any{"reason": "typed wrong", "hsn_code": "30049099", "pack_size": "10x15"}, http.StatusOK)
	after := invObj(t, first.body)
	require.Equal(t, "30049099", after["hsn_code"])
	require.Equal(t, "10x15", after["pack_size"])
	require.Equal(t, before["dosage_form"], after["dosage_form"])
	require.Equal(t, after, invGetProduct(t, f, tok, id))

	refused := func(body map[string]any, status int, code string) {
		t.Helper()
		r := f.authedJSON(t, http.MethodPost, url, tok, body)
		require.Equal(t, status, r.status, "%v: %s", body, r.body)
		require.Equal(t, code, decodeErrorCode(t, r.body), "%v", body)
	}
	refused(map[string]any{"reason": "x", "pack_size": "10x15"}, http.StatusUnprocessableEntity, "nothing_to_correct")
	refused(map[string]any{"reason": "x", "hsn_code": "12345"}, http.StatusUnprocessableEntity, "validation_failed")
	refused(map[string]any{"pack_size": "20x10"}, http.StatusUnprocessableEntity, "validation_failed")
	require.Equal(t, after, invGetProduct(t, f, tok, id), "a refusal writes nothing")
	requireOneCorrectionEvent(t, f.Pool, "inventory.product_corrected.v1", "product_id", id, admin.MembershipID, "pack_size")

	other := f.registerAndLogin(t, "productcorr2").AccessToken
	r := f.authedJSON(t, http.MethodPost, url, other, map[string]any{"reason": "x"})
	require.Equal(t, http.StatusNotFound, r.status, "%s", r.body)

	for _, own := range []bool{true, false} {
		r = f.authedJSON(t, http.MethodPatch, "/api/v1/inventory/products/"+id, tok, map[string]any{"own_brand": own})
		require.Equal(t, http.StatusOK, r.status, "%s", r.body)
		require.Equal(t, own, invGetProduct(t, f, tok, id)["own_brand"])
	}

	// own_brand is kept on create too.
	for _, own := range []bool{true, false} {
		made := invCreateProduct(t, f, tok, fmt.Sprintf("OWN-%t", own), map[string]any{"own_brand": own})
		require.Equal(t, own, invGetProduct(t, f, tok, made)["own_brand"])
	}
}

// requireOneCorrectionEvent checks the audit record of a correction: exactly one outbox event of
// eventType for the record (the replay wrote none), naming who corrected which fields and why.
func requireOneCorrectionEvent(t *testing.T, pool *pgxpool.Pool, eventType, idKey, id, membershipID string, fields ...string) {
	t.Helper()
	type corrected struct {
		BatchID       string   `json:"batch_id"`
		ProductID     string   `json:"product_id"`
		ChangedFields []string `json:"changed_fields"`
		Reason        string   `json:"reason"`
		By            string   `json:"corrected_by_membership_id"`
	}
	var found []corrected
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
		if row.Message.Metadata.Get(messaging.HeaderEventType) != eventType {
			continue
		}
		var c corrected
		require.NoError(t, json.Unmarshal(row.Message.Payload, &c))
		if (idKey == "batch_id" && c.BatchID == id) || (idKey == "product_id" && c.ProductID == id) {
			found = append(found, c)
		}
	}
	require.Len(t, found, 1, "%s for %s", eventType, id)
	require.Equal(t, fields, found[0].ChangedFields)
	require.Equal(t, "typed wrong", found[0].Reason)
	require.Equal(t, membershipID, found[0].By)
}
