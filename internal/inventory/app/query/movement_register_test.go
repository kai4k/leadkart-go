package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

type movementReader struct {
	filter query.MovementRegisterFilter
	resume *pagination.Cursor
}

func (r *movementReader) ListRegister(_ context.Context, _ tenancy.ID, f query.MovementRegisterFilter, _ listquery.Sort, _ pagination.Cursor, _ int) (query.MovementRegisterScan, error) {
	r.filter = f
	return query.MovementRegisterScan{Resume: r.resume}, nil
}

// The days asked for are the company's business days (IST by default): 1 December starts at 18:30 UTC on 30
// November, and "to 1 December" takes in the whole of that day.
func TestListMovementRegisterHandler_ReadsDaysAsTheCompanysBusinessDays(t *testing.T) {
	t.Parallel()
	reader := &movementReader{}
	first := day(2026, 12, 1)

	_, err := query.NewListMovementRegisterHandler(reader, undone{}, policytest.Default()).Handle(t.Context(), query.ListMovementRegisterQuery{
		TenantID: tenancy.ID(uuid.NewString()), Sort: listquery.Sort{Key: "occurred", Dir: listquery.Desc}, From: &first, To: &first,
	})

	require.NoError(t, err)
	require.NotNil(t, reader.filter.OccurredFrom)
	require.NotNil(t, reader.filter.OccurredBefore)
	assert.Equal(t, time.Date(2026, 11, 30, 18, 30, 0, 0, time.UTC), reader.filter.OccurredFrom.UTC())
	assert.Equal(t, time.Date(2026, 12, 1, 18, 30, 0, 0, time.UTC), reader.filter.OccurredBefore.UTC())
}

func TestListMovementRegisterHandler_AShortScanStillOffersTheNextPage(t *testing.T) {
	t.Parallel()
	sort := listquery.Sort{Key: "occurred", Dir: listquery.Desc}
	resume := query.MovementKey{ID: uuid.NewString(), OccurredAt: registerNow()}.Cursor(sort)

	page, err := query.NewListMovementRegisterHandler(&movementReader{resume: &resume}, undone{}, policytest.Default()).Handle(t.Context(),
		query.ListMovementRegisterQuery{TenantID: tenancy.ID(uuid.NewString()), Sort: sort})

	require.NoError(t, err)
	assert.Empty(t, page.Items)
	assert.True(t, page.HasMore)
	assert.NotEmpty(t, page.NextCursor)
}
