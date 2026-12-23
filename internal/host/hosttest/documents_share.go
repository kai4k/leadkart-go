//go:build integration

package hosttest

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
)

// storedAnswer is what the idempotency table holds for one command: read through the production
// store, scoped by the production caller keyer, for the body tryDo sends.
func (f HTTPFixture) StoredAnswer(t *testing.T, path, token, commandID string, body any) idempotency.Record {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	sent := &bytes.Buffer{}
	require.NoError(t, json.NewEncoder(sent).Encode(body))
	stored, err := idempotency.NewPostgresStore(f.Pool).Get(t.Context(), authn.IdempotencyCallerKeyer(f.Issuer)(req),
		uuid.MustParse(commandID), sha256.Sum256(sent.Bytes()))
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, stored.ResponseStatus, "no stored answer for the command")
	return stored
}
