package command_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

type fakeStockFacts struct {
	calls int
	err   error
}

func (s *fakeStockFacts) Recompute(context.Context, tenant.ID, []product.ID, []batch.ID) error {
	s.calls++
	return s.err
}

func TestRecomputeStockFactsHandler(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	for name, tc := range map[string]struct {
		cmd       command.RecomputeStockFactsCommand
		storeErr  error
		wantCalls int
		wantErr   bool
	}{
		"products":      {cmd: command.RecomputeStockFactsCommand{TenantID: "t", ProductIDs: []product.ID{"p"}}, wantCalls: 1},
		"batches":       {cmd: command.RecomputeStockFactsCommand{TenantID: "t", BatchIDs: []batch.ID{"b"}}, wantCalls: 1},
		"nothing named": {cmd: command.RecomputeStockFactsCommand{TenantID: "t"}},
		"no tenant":     {cmd: command.RecomputeStockFactsCommand{ProductIDs: []product.ID{"p"}}, wantErr: true},
		"store fails":   {cmd: command.RecomputeStockFactsCommand{TenantID: "t", BatchIDs: []batch.ID{"b"}}, storeErr: boom, wantCalls: 1, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := &fakeStockFacts{err: tc.storeErr}
			err := command.NewRecomputeStockFactsHandler(store).Handle(t.Context(), tc.cmd)
			require.Equal(t, tc.wantErr, err != nil)
			require.Equal(t, tc.wantCalls, store.calls)
		})
	}
}
