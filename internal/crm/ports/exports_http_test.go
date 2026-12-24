package ports

import (
	"log/slog"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/crm/app"
)

// What a member types into a lead filter can name a person, so the export audit keeps only that it was set.
func TestLeadsExport_AuditKeepsNoTypedText(t *testing.T) {
	t.Parallel()
	x := leadsExport(slog.New(slog.DiscardHandler), app.Application{}, nil)
	q := url.Values{}
	for _, key := range []string{"name", "phone", "gstin", "city", "district", "pincode", "product_range", "dosage_form"} {
		q.Set(key, "9876543210")
	}

	kept := tablehttp.AuditParams(q, x.Spec, x.TextParams)

	require.Len(t, kept, len(q))
	for key, value := range kept {
		require.Equal(t, "set", value, key)
	}
}
