package ports

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
)

// What each filter param becomes at the repository, and which values the shared grammar refuses.
func TestParseListFilter_W3(t *testing.T) {
	t.Parallel()
	all := poolClaims(permission.IdentityPermissions.Crm.Leads.ReadAll)
	// 2026-12-17 09:00 UTC is 14:30 on the company's business day (+330): its civil date is the 17th
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC).Add(-330 * time.Minute) }

	accepted := []struct {
		name, query string
		check       func(t *testing.T, f crmlead.ListFilter)
	}{
		{"repeatable stages", "stage=new&stage=contacted", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, []crmlead.Stage{crmlead.StageNew, crmlead.StageContacted}, f.Stages)
		}},
		{"the most cities a list reads one at a time", cityQuery(crmlead.MaxCityFilter), func(t *testing.T, f crmlead.ListFilter) {
			require.Len(t, f.Cities, crmlead.MaxCityFilter)
		}},
		{"one city in other spellings is one city (its key: lower case, trimmed)", "city=Pune&city=pune&city=%20PUNE%20&city=Nashik", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, []string{"pune", "nashik"}, f.Cities)
		}},
		{"the most cities, each asked in two spellings", cityQuery(crmlead.MaxCityFilter) + "&" + strings.ToUpper(cityQuery(crmlead.MaxCityFilter)), func(t *testing.T, f crmlead.ListFilter) {
			require.Len(t, f.Cities, crmlead.MaxCityFilter)
		}},
		{"temperatures", "temperature=hot", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, []crmlead.Temperature{crmlead.TemperatureHot}, f.Temperatures)
		}},
		{"place filters", "city=Pune&district=Pune&state=27&pincode=411001", func(t *testing.T, f crmlead.ListFilter) {
			require.Len(t, f.Cities, 1)
			require.Equal(t, []string{"27"}, f.States)
			require.Equal(t, []string{"411001"}, f.Pincodes)
		}},
		{"ten digits are an exact phone", "phone=98765%2043210", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, "9876543210", f.PhoneExact)
			require.Empty(t, f.PhonePrefix)
		}},
		{"fewer digits are a phone prefix", "phone=98765", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, "98765", f.PhonePrefix)
			require.Empty(t, f.PhoneExact)
		}},
		{"gstin", "gstin=27AAPFU0939F1ZV", func(t *testing.T, f crmlead.ListFilter) {
			require.Equal(t, "27AAPFU0939F1ZV", f.GSTIN)
		}},
		{"created dates are inclusive civil days on the business day", "created_from=2026-12-01&created_to=2026-12-03", func(t *testing.T, f crmlead.ListFilter) {
			require.NotNil(t, f.Created.From)
			require.NotNil(t, f.Created.To)
			require.True(t, f.Created.From.Equal(day(1)), "from %s", f.Created.From)
			require.True(t, f.Created.To.Equal(day(4)), "to %s (the day after: exclusive)", f.Created.To)
		}},
		{"follow-up today", "follow_up=today", func(t *testing.T, f crmlead.ListFilter) {
			require.True(t, f.FollowUp.From.Equal(day(17)))
			require.True(t, f.FollowUp.To.Equal(day(18)))
		}},
		{"no follow-up", "follow_up=none", func(t *testing.T, f crmlead.ListFilter) { require.True(t, f.NoFollowUp) }},
		{"flags", "has_phone=true&has_gst=true&has_drug_licence=false", func(t *testing.T, f crmlead.ListFilter) {
			require.True(t, f.HasPhone)
			require.True(t, f.HasGST)
			require.False(t, f.HasDrugLicence)
		}},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, repo := listLeadsWith(t, all, tc.query)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, 1, repo.calls)
			if tc.check != nil {
				tc.check(t, repo.last)
			}
		})
	}

	refused := []struct{ name, query, code string }{
		{"a stage nobody has", "stage=gone", "invalid_filter"},
		{"a pincode that is not six digits", "pincode=4110", "invalid_filter"},
		{"a state that is not a GST code", "state=99", "invalid_filter"},
		{"a phone that is not digits", "phone=abc", "invalid_filter"},
		{"a gstin of the wrong length", "gstin=27AAPFU", "search_query_too_short"},
		{"two searches at once", "name=sha&phone=98765", "invalid_filter"},
		{"a date that is not a date", "created_from=yesterday", "invalid_created_from"},
		{"a range that ends before it starts", "created_from=2026-12-03&created_to=2026-12-01", "invalid_created_range"},
		{"a follow-up bucket nobody offers", "follow_up=soon", "invalid_filter"},
		{"a flag that is not a boolean", "has_phone=maybe", "invalid_filter"},
		{"a sort nobody offers", "sort=city:asc", "invalid_sort"},
		{"the pool offers only created:desc", "owner=none&sort=name:asc", "sort_not_offered"},
		{"more cities than a list reads one at a time", cityQuery(crmlead.MaxCityFilter + 1), "too_many_values"},
	}
	for _, tc := range refused {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			t.Parallel()
			rec, repo := listLeadsWith(t, all, tc.query)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), `"error":"`+tc.code+`"`)
			require.Zero(t, repo.calls)
		})
	}
}

// A cursor belongs to the sort that issued it.
func TestListLeads_CursorOfAnotherSortIsRefused(t *testing.T) {
	t.Parallel()
	all := poolClaims(permission.IdentityPermissions.Crm.Leads.ReadAll)
	rec, repo := listLeadsWith(t, all, "sort=created:desc&cursor=bm90LWEtY3Vyc29y")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), `"error":"invalid_cursor"`)
	require.Zero(t, repo.calls)
}

// cityQuery is n distinct city filters.
func cityQuery(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = "city=city" + strconv.Itoa(i)
	}
	return strings.Join(parts, "&")
}
