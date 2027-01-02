package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

type lastOrderDatesStub struct {
	dates map[string]time.Time
	err   error
}

func (s lastOrderDatesStub) LastOrderDates(context.Context, tenancy.ID, []string) (map[string]time.Time, error) {
	return s.dates, s.err
}

func TestLastOrderDatesHandler(t *testing.T) {
	t.Parallel()
	want := map[string]time.Time{"lead": time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)}
	q := query.LastOrderDatesQuery{TenantID: "t", LeadIDs: []string{"lead"}}

	got, err := query.NewLastOrderDatesHandler(lastOrderDatesStub{dates: want}).Handle(t.Context(), q)
	require.NoError(t, err)
	require.Equal(t, want, got)

	down := errors.New("down")
	_, err = query.NewLastOrderDatesHandler(lastOrderDatesStub{err: down}).Handle(t.Context(), q)
	require.ErrorIs(t, err, down)
}
