//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture / newFilesFixture bound the start of Postgres;
// per-request HTTP uses t.Context().

package ports_test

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
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
)

// httpStockedBatch adds a batch holding qty received units and answers its id.
func httpStockedBatch(t *testing.T, f hosttest.HTTPFixture, tok, productID, number string, qty int) string {
	t.Helper()
	r := hosttest.InvAddBatch(t, f, tok, productID, number, time.Now().UTC().AddDate(1, 0, 0), map[string]any{"initial_quantity": qty})
	require.Equal(t, http.StatusCreated, r.Status, "%s", r.Body)
	id, _ := hosttest.InvObj(t, r.Body)["batch_id"].(string)
	require.NotEmpty(t, id, "%s", r.Body)
	return id
}

func httpBatch(t *testing.T, f hosttest.HTTPFixture, tok, batchID string) map[string]any {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, tok, nil)
	require.Equal(t, http.StatusOK, r.Status, "%s", r.Body)
	return hosttest.InvObj(t, r.Body)
}

func TestHTTP_BatchCorrection_BeforeAndAfterUse(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tok := f.RegisterAndLogin(t, "batchcorr").AccessToken
	p := hosttest.InvCreateProduct(t, f, tok, "CORR-1", nil)
	id := httpStockedBatch(t, f, tok, p, "B-TYPO", 10)
	httpStockedBatch(t, f, tok, p, "B-OTHER", 1)
	url := "/api/v1/inventory/batches/" + id + "/corrections"
	before := httpBatch(t, f, tok, id)
	require.Equal(t, false, before["committed"])
	require.Nil(t, before["replaced_by_batch_id"])
	require.Nil(t, before["rebatch_in_transit"])

	r := f.AuthedJSON(t, http.MethodPost, url, tok, map[string]any{"reason": "typed wrong", "batch_number": "B-RIGHT", "mrp_paise": 26000})
	require.Equal(t, http.StatusOK, r.Status, "%s", r.Body)
	after := hosttest.InvObj(t, r.Body)
	require.Equal(t, "B-RIGHT", after["batch_number"])
	require.EqualValues(t, 26000, after["mrp_paise"])
	require.Equal(t, before["expiry_month"], after["expiry_month"])
	require.Equal(t, before["manufacturer_name"], after["manufacturer_name"])
	require.EqualValues(t, 10, after["quantity_on_hand"])
	require.Equal(t, after, httpBatch(t, f, tok, id))

	refused := func(body map[string]any, status int, code string) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, url, tok, body)
		require.Equal(t, status, r.Status, "%v: %s", body, r.Body)
		require.Equal(t, code, hosttest.DecodeErrorCode(t, r.Body), "%v", body)
	}
	refused(map[string]any{"reason": "x", "batch_number": "B-OTHER"}, http.StatusConflict, "batch_number_taken")
	refused(map[string]any{"reason": "x", "batch_number": "B-RIGHT"}, http.StatusUnprocessableEntity, "nothing_to_correct")
	refused(map[string]any{"batch_number": "B-NEW"}, http.StatusUnprocessableEntity, "validation_failed")
	require.Equal(t, after, httpBatch(t, f, tok, id), "a refusal writes nothing")

	// Another company's batch is not there, whatever the body says.
	other := f.RegisterAndLogin(t, "batchcorr2").AccessToken
	r = f.AuthedJSON(t, http.MethodPost, url, other, map[string]any{"reason": "x"})
	require.Equal(t, http.StatusNotFound, r.Status, "%s", r.Body)

	r = hosttest.InvMove(t, f, tok, id, "outbound", 1)
	require.Equal(t, http.StatusCreated, r.Status, "%s", r.Body)
	require.Equal(t, true, httpBatch(t, f, tok, id)["committed"])
	refused(map[string]any{"reason": "late", "mrp_paise": 27000}, http.StatusConflict, "batch_committed")
}

func TestHTTP_BatchCorrection_ReplayWritesOnce(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewFilesFixture(t) // behind the public chain: the replays need the idempotency inbox
	admin := f.RegisterAndLogin(t, "batchreplay")
	tok := admin.AccessToken
	p := hosttest.InvCreateProduct(t, f, tok, "CORR-2", nil)
	id := httpStockedBatch(t, f, tok, p, "B-ONE", 5)
	version, _ := httpBatch(t, f, tok, id)["version"].(float64)

	first := f.SendOnceThenReplay(t, http.MethodPost, "/api/v1/inventory/batches/"+id+"/corrections", tok,
		"0190f1e2-0000-7000-8000-0000000d5001", map[string]any{"reason": "typed wrong", "batch_number": "B-TWO"}, http.StatusOK)
	require.Equal(t, "B-TWO", hosttest.InvObj(t, first.Body)["batch_number"])
	require.EqualValues(t, version+1, httpBatch(t, f, tok, id)["version"])
	requireOneCorrectionEvent(t, f.Pool, "inventory.batch_corrected.v1", "batch_id", id, admin.MembershipID, "batch_number")
}

func TestHTTP_ProductCorrection_AndOwnBrand(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewFilesFixture(t) // behind the public chain: the replay needs the idempotency inbox
	admin := f.RegisterAndLogin(t, "productcorr")
	tok := admin.AccessToken
	id := hosttest.InvCreateProduct(t, f, tok, "PCORR-1", nil)
	url := "/api/v1/inventory/products/" + id + "/corrections"
	before := hosttest.InvGetProduct(t, f, tok, id)

	first := f.SendOnceThenReplay(t, http.MethodPost, url, tok, "0190f1e2-0000-7000-8000-0000000d7001",
		map[string]any{"reason": "typed wrong", "hsn_code": "30049099", "pack_size": "10x15"}, http.StatusOK)
	after := hosttest.InvObj(t, first.Body)
	require.Equal(t, "30049099", after["hsn_code"])
	require.Equal(t, "10x15", after["pack_size"])
	require.Equal(t, before["dosage_form"], after["dosage_form"])
	require.Equal(t, after, hosttest.InvGetProduct(t, f, tok, id))

	refused := func(body map[string]any, status int, code string) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodPost, url, tok, body)
		require.Equal(t, status, r.Status, "%v: %s", body, r.Body)
		require.Equal(t, code, hosttest.DecodeErrorCode(t, r.Body), "%v", body)
	}
	refused(map[string]any{"reason": "x", "pack_size": "10x15"}, http.StatusUnprocessableEntity, "nothing_to_correct")
	refused(map[string]any{"reason": "x", "hsn_code": "12345"}, http.StatusUnprocessableEntity, "validation_failed")
	refused(map[string]any{"pack_size": "20x10"}, http.StatusUnprocessableEntity, "validation_failed")
	require.Equal(t, after, hosttest.InvGetProduct(t, f, tok, id), "a refusal writes nothing")
	requireOneCorrectionEvent(t, f.Pool, "inventory.product_corrected.v1", "product_id", id, admin.MembershipID, "pack_size")

	other := f.RegisterAndLogin(t, "productcorr2").AccessToken
	r := f.AuthedJSON(t, http.MethodPost, url, other, map[string]any{"reason": "x"})
	require.Equal(t, http.StatusNotFound, r.Status, "%s", r.Body)

	for _, own := range []bool{true, false} {
		r = f.AuthedJSON(t, http.MethodPatch, "/api/v1/inventory/products/"+id, tok, map[string]any{"own_brand": own})
		require.Equal(t, http.StatusOK, r.Status, "%s", r.Body)
		require.Equal(t, own, hosttest.InvGetProduct(t, f, tok, id)["own_brand"])
	}

	// own_brand is kept on create too.
	for _, own := range []bool{true, false} {
		made := hosttest.InvCreateProduct(t, f, tok, fmt.Sprintf("OWN-%t", own), map[string]any{"own_brand": own})
		require.Equal(t, own, hosttest.InvGetProduct(t, f, tok, made)["own_brand"])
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
