//go:build integration

package hosttest

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
)

// printed fetches one document and answers its page.
func (f HTTPFixture) Printed(t *testing.T, token, path string) string {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/documents/"+path, token, nil)
	f.WantStatus(t, "print "+path, r, http.StatusOK)
	require.Equal(t, "text/html; charset=utf-8", r.Header.Get("Content-Type"))
	return string(r.Body)
}

// archived reads the kept one-copy file of one version of a record.
func (f HTTPFixture) Archived(t *testing.T, tenantID, slug, sourceID string, version int64) error {
	t.Helper()
	_, err := adapters.NewRenditionRepository(DepsOf(f.Pool, time.Now).Tx).GetByKey(t.Context(), tenancy.ID(tenantID),
		rendition.Key{Kind: kind.Slug(slug), SourceID: sourceID, SourceVersion: version, Variant: rendition.VariantShare})
	return err
}
