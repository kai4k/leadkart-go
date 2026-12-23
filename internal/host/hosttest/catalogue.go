//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

const CataloguePath = "/api/v1/platform/catalogue"

func (f PlatformHTTP) CatalogueLead(t *testing.T, op, id string) platformports.CatalogueLeadDetailDto {
	t.Helper()
	r := f.Id.AuthedJSON(t, http.MethodGet, CataloguePath+"/leads/"+id, op, nil)
	var d platformports.CatalogueLeadDetailDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &d) != nil {
		t.Fatalf("catalogue lead: %d %s", r.Status, r.Body)
	}
	return d
}
