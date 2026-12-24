//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"

	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

var SupplyMobileSeq atomic.Int64

const ContactsPath = "/api/v1/platform/unverified-contacts"

func (f PlatformHTTP) CreateContact(t *testing.T, op string, req platformports.CreateUnverifiedContactRequest) platformports.CreateUnverifiedContactResponse {
	t.Helper()
	r := f.Id.AuthedJSON(t, http.MethodPost, ContactsPath, op, req)
	var out platformports.CreateUnverifiedContactResponse
	if r.Status != http.StatusCreated || json.Unmarshal(r.Body, &out) != nil {
		t.Fatalf("create contact: %d %s", r.Status, r.Body)
	}
	return out
}

func (f PlatformHTTP) ContactDetail(t *testing.T, op, id string) platformports.ContactDetailDto {
	t.Helper()
	r := f.Id.AuthedJSON(t, http.MethodGet, ContactsPath+"/"+id, op, nil)
	var d platformports.ContactDetailDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &d) != nil {
		t.Fatalf("contact detail: %d %s", r.Status, r.Body)
	}
	return d
}
