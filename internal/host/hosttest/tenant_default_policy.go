//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) GetTenantDto(t *testing.T, tok, path string) ports.TenantDto {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, path, tok, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, r.Status, r.Body)
	}
	var dto ports.TenantDto
	if err := json.Unmarshal(r.Body, &dto); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return dto
}
