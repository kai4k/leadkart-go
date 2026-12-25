//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
package service_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/people/ports"
)

func TestComponent_DailyReport_IsDecidedBySomeoneElse(t *testing.T) {
	t.Parallel()
	do, _, _, _ := serve(t)

	const day = `{"date":"2027-01-04","notes":"Visited two chemists","plan":"Follow up"}`
	one := "daily-reports/" + do("rep", http.MethodPost, "daily-reports", day, http.StatusCreated)["id"].(string)
	require.Equal(t, ports.ErrCodeReportExists, do("rep", http.MethodPost, "daily-reports", day, http.StatusConflict)["error"])
	do("peer", http.MethodGet, one, "", http.StatusNotFound)
	do("peer", http.MethodPost, one+"/submit", "", http.StatusNotFound)
	do("rep", http.MethodPost, one+"/submit", "", http.StatusOK)
	do("rep", http.MethodPost, one+"/approve", `{}`, http.StatusForbidden)
	// Every sort is its own statement: each must run and find the submitted day.
	for _, query := range []string{"sort=date:desc", "sort=date:asc", "sort=submitted:desc", "box=to_review"} {
		require.Len(t, do("manager", http.MethodGet, "daily-reports?box=all&"+query, "", http.StatusOK)["items"], 1, query)
	}
	require.Equal(t, "approved", do("manager", http.MethodPost, one+"/approve", `{}`, http.StatusOK)["state"])

	own := "daily-reports/" + do("manager", http.MethodPost, "daily-reports", day, http.StatusCreated)["id"].(string)
	do("manager", http.MethodPost, own+"/submit", "", http.StatusOK)
	require.Equal(t, ports.ErrCodeSelfDecision, do("manager", http.MethodPost, own+"/approve", `{}`, http.StatusForbidden)["error"])
}

func TestComponent_Review_IsHiddenUntilSharedAndNeverOnesOwn(t *testing.T) {
	t.Parallel()
	do, rep, _, _ := serve(t)

	body := `{"member":"` + rep + `","month":"2026-12","rating":4,"strengths":"steady"}`
	do("rep", http.MethodPost, "reviews", body, http.StatusForbidden)
	one := "reviews/" + do("manager", http.MethodPost, "reviews", body, http.StatusCreated)["id"].(string)
	do("rep", http.MethodGet, one, "", http.StatusNotFound)
	do("peer", http.MethodGet, one, "", http.StatusNotFound)
	// Another's draft is hidden from someone whose reach covers the member.
	do("owner", http.MethodGet, one, "", http.StatusNotFound)
	do("owner", http.MethodPost, one+"/share", "", http.StatusNotFound)
	require.Empty(t, do("owner", http.MethodGet, "reviews?box=team", "", http.StatusOK)["items"])
	require.Len(t, do("manager", http.MethodGet, "reviews?box=team", "", http.StatusOK)["items"], 1)
	do("manager", http.MethodPost, one+"/share", "", http.StatusOK)
	require.Equal(t, ports.ErrCodeNotReviewer, do("owner", http.MethodPatch, one, `{"rating":1}`, http.StatusForbidden)["error"])
	do("rep", http.MethodGet, one, "", http.StatusOK)
	require.Len(t, do("rep", http.MethodGet, "reviews", "", http.StatusOK)["items"], 1)
	require.Empty(t, do("peer", http.MethodGet, "reviews", "", http.StatusOK)["items"])
	do("manager", http.MethodGet, "reviews/board?month=2026-12", "", http.StatusOK)
	do("peer", http.MethodPost, one+"/acknowledge", `{}`, http.StatusNotFound)
	do("rep", http.MethodPost, one+"/acknowledge", `{}`, http.StatusOK)
	require.Equal(t, ports.ErrCodeReviewAcknowledged, do("manager", http.MethodPost, one+"/share", "", http.StatusConflict)["error"])
}
