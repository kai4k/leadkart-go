package query_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestLeadsByPhone_NamesTheLeadHoldingEachPhone(t *testing.T) {
	t.Parallel()
	const tid = tenant.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	leads := crmleadtest.NewFakeRepository()
	l, err := crmlead.NewImported("01923400-0000-7000-8000-eeeeeeee0001", tid,
		crmlead.Profile{ContactName: "Sharma Medicals", PhoneE164: "+919829012345"},
		bulkimport.Origin{ImportID: uuid.MustParse("01923400-0000-7000-8000-dddddddd0001"), SourceKey: "C1"}, "01923400-0000-7000-8000-cccccccc00a1", [16]byte{},
		time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.NoError(t, leads.Add(t.Context(), l))

	got, err := query.NewLeadsByPhoneHandler(leads).Handle(t.Context(),
		query.LeadsByPhoneQuery{TenantID: tid, Phones: []string{"+919829012345", "+919000000000", ""}})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"+919829012345": "01923400-0000-7000-8000-eeeeeeee0001"}, got)
}
