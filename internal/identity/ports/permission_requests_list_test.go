package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest/permissionrequesttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
)

func approverQueueApp() app.Application {
	var a app.Application
	a.Commands.ListDecidablePermissionRequests = command.NewListDecidablePermissionRequestsHandler(inlineUoW{},
		permissionrequesttest.NewFakeRepository(), membershiptest.NewFakeRepository(), roletest.NewFakeRepository(), bodyPersons{}, func() time.Time { return bodyNow })
	return a
}

// nobodyDecides is a caller who can decide nothing, so the queue answers an empty page without reading the store.
func nobodyDecides() *jwt.Claims {
	c, rank := azClaims(), 100
	c.Rank = &rank
	return c
}

// The approver queue answers the applied sort and refuses what it does not read.
func TestApproverQueue_SortAndFilterGrammar(t *testing.T) {
	t.Parallel()
	const path = "/api/v1/permission-requests?role=approver"
	for query, sort := range map[string]string{"": "created:asc", "&sort=created:desc": "created:desc", "&requester=0190a000-0000-7000-8000-000000000001&created_from=2026-12-01&created_to=2026-12-02": "created:asc"} {
		rec := azServeApp(t, approverQueueApp(), nobodyDecides(), "GET", path+query, "")
		var body struct {
			Sort string `json:"sort"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK || body.Sort != sort {
			t.Errorf("%q: status %d %s, want 200 sort %s", query, rec.Code, rec.Body.String(), sort)
		}
	}
	for query, code := range map[string]string{
		"&sort=name:asc":          "invalid_sort",
		"&requester=nope":         "invalid_filter",
		"&created_from=yesterday": "invalid_created_from",
		"&cursor=nope":            "invalid_cursor",
	} {
		rec := azServeApp(t, approverQueueApp(), nobodyDecides(), "GET", path+query, "")
		var body struct {
			Code string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusBadRequest || body.Code != code {
			t.Errorf("%q: status %d %s, want 400 %s", query, rec.Code, rec.Body.String(), code)
		}
	}
}
