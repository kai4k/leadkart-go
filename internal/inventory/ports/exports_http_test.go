package ports

import (
	"log/slog"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
)

// What a member types into a medicine or batch filter is free text, so the export audit keeps only that it was set.
func TestInventoryExports_AuditKeepsNoTypedText(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	products, batches := productsExport(log, app.Application{}), batchesExport(log, app.Application{})
	asked := func(keys ...string) url.Values {
		q := url.Values{}
		for _, key := range keys {
			q.Set(key, "9876543210")
		}
		return q
	}
	medicines := asked("search", "category", "dosage_form", "manufacturer")
	register := asked("q", "maker")

	for name, kept := range map[string]map[string]string{
		"medicines": tablehttp.AuditParams(medicines, products.Spec, products.TextParams),
		"batches":   tablehttp.AuditParams(register, batches.Spec, batches.TextParams),
	} {
		require.NotEmpty(t, kept, name)
		for key, value := range kept {
			require.Equal(t, "set", value, "%s %s", name, key)
		}
	}
	require.Len(t, tablehttp.AuditParams(medicines, products.Spec, products.TextParams), len(medicines))
	require.Len(t, tablehttp.AuditParams(register, batches.Spec, batches.TextParams), len(register))
}
