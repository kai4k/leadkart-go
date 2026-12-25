package jobs_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/app/jobs"
	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
)

type tenants struct{}

func (tenants) TenantsGrantingLeave(context.Context) ([]tenancy.ID, error) {
	return []tenancy.ID{"t1"}, nil
}

type staff struct{ attendance.Directory }

func (staff) Members(context.Context, tenancy.ID) ([]attendance.Member, error) {
	return []attendance.Member{{ID: "here"}, {ID: "gone", LeftAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}, nil
}

type granter struct{ got command.GrantLeaveCommand }

func (g *granter) Handle(_ context.Context, c command.GrantLeaveCommand) error {
	g.got = c
	return nil
}

func TestLeaveGrantWorker_SkipsMembersWhoLeft(t *testing.T) {
	t.Parallel()
	g := &granter{}
	require.NoError(t, jobs.NewLeaveGrantWorker(tenants{}, staff{}, g, slog.New(slog.DiscardHandler)).Work(t.Context(), nil))
	require.Len(t, g.got.Members, 1)
	require.Contains(t, g.got.Members, "here")
}
