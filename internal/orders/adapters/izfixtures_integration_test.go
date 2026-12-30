//go:build integration

package adapters_test

import (
	"context"
	"crypto/md5" //nolint:gosec // names a test seed's rows (md5(seed || key) as uuid), not a secret
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
)

// md5UUID is md5(concat of parts) as uuid text: the naming the owner seeds (ownerseed/sql/orders_owner_seed.sql) give their rows.
func md5UUID(parts ...any) string {
	var b strings.Builder
	for _, p := range parts {
		fmt.Fprint(&b, p)
	}
	return uuid.UUID(md5.Sum([]byte(b.String()))).String() //nolint:gosec // see the import
}

// replicaOwner connects as the schema owner with foreign-key triggers off for the connection: a gate seeds rows of a graph it does not build.
func replicaOwner(t *testing.T) (*pgx.Conn, *ownerseed.Queries) {
	t.Helper()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	q := ownerseed.New(owner)
	require.NoError(t, q.OrdersIZReplicaRole(t.Context()))
	return owner, q
}

// dbToday is the database's current_date.
func dbToday(t *testing.T, q *ownerseed.Queries) time.Time {
	t.Helper()
	s, err := q.OrdersIZCurrentDate(t.Context())
	require.NoError(t, err)
	d, err := time.Parse(time.DateOnly, s)
	require.NoError(t, err)
	return d
}

// authorOrNil reads an author column the seed query returned as "" for NULL.
func authorOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
