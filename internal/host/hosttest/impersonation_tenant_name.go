//go:build integration

package hosttest

import (
	"encoding/json"
	"testing"
)

// jsonObject decodes a body into a loose map so the test sees exactly what is on the wire.
func JsonObject(t *testing.T, r HttpResp) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("decode %s: %v", r.Body, err)
	}
	return m
}
