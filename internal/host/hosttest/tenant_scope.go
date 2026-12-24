//go:build integration

package hosttest

import (
	"encoding/json"
	"testing"
)

const UnknownTenantID = "0190a000-0000-7000-8000-0000000000ee"

func ScopeHdr(tenantID string) map[string]string { return map[string]string{"X-Tenant-Id": tenantID} }

func DecodeErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode error body %s: %v", body, err)
	}
	if v, ok := m["error"].(string); ok {
		return v
	}
	v, _ := m["code"].(string)
	return v
}
