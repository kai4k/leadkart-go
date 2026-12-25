//go:build integration

// SQL-CONTRACT COVERAGE for this file: documents.share_links — the round trip, the revocation and the
// two reads' plans.
//
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.

package adapters_test

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	ownerseed "github.com/leadkart/leadkart-go/internal/common/pgtest/ownerseed/db"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
)

func TestShareLinkRepository_RoundTripAndRevoke(t *testing.T) {
	t.Parallel()
	tx := pg.NewTransactor(sharedPG.Pool(t))
	repo := adapters.NewShareLinkRepository(tx)
	tid, other := tenancy.ID(uuid.NewString()), tenancy.ID(uuid.NewString())
	at := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	by := rendition.Author{MembershipID: memberid.ID(uuid.NewString())}
	r, err := rendition.New(rendition.ID(uuid.NewString()), tid,
		rendition.Key{Kind: kind.Invoice, SourceID: uuid.NewString(), SourceVersion: 1, Variant: rendition.VariantShare},
		"INV/1", 1, []byte("%PDF"), 1, rendition.TriggerRequested, by, at)
	require.NoError(t, err)
	require.NoError(t, adapters.NewRenditionRepository(tx).Add(t.Context(), r))
	token, err := sharelink.NewToken(rand.Reader)
	require.NoError(t, err)
	link, err := sharelink.NewShareLink(sharelink.ID(uuid.NewString()), tid, r, 7, token, by, at)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), link))

	hash, ok := sharelink.HashToken(token)
	require.True(t, ok)
	byToken, err := repo.GetByTokenHash(t.Context(), hash)
	require.NoError(t, err)
	assert.Equal(t, link, byToken)
	byID, err := repo.GetByID(t.Context(), tid, link.ID())
	require.NoError(t, err)
	assert.Equal(t, link, byID)
	_, err = repo.GetByID(t.Context(), other, link.ID())
	require.ErrorIs(t, err, sharelink.ErrNotFound)

	require.NoError(t, repo.UpdateByID(t.Context(), tid, link.ID(), func(l *sharelink.ShareLink) (bool, error) {
		return true, l.Revoke("wrong party", by, at.Add(time.Hour))
	}))
	listed, err := repo.ListBySource(t.Context(), tid, kind.Invoice, link.SourceID(), sharelink.ListLimit)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, "wrong party", listed[0].RevokeReason())
	assert.Equal(t, at.Add(time.Hour), listed[0].RevokedAt())
	assert.Equal(t, by, listed[0].RevokedBy())
	theirs, err := repo.ListBySource(t.Context(), other, kind.Invoice, link.SourceID(), sharelink.ListLimit)
	require.NoError(t, err)
	assert.Empty(t, theirs)

	// A revocation is written once: a second write finds no live row.
	require.Error(t, repo.UpdateByID(t.Context(), tid, link.ID(), func(*sharelink.ShareLink) (bool, error) { return true, nil }))
}

func TestShareLinks_ReadsUseTheirIndexes(t *testing.T) {
	t.Parallel()
	const seed, renditions, table = "shl", "documents.renditions", "documents.share_links"
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	tid := pgtest.Company(seed, 0)
	// Given back in this order: the links refer to the renditions.
	seeds := ownerseed.New(owner)
	require.NoError(t, seeds.SeedShareLinkRenditions(ctx, seed))
	require.NoError(t, seeds.SeedShareLinks(ctx, seed))
	pgtest.Analyze(t, owner, renditions, table)

	one, err := seeds.AnyShareLinkOfCompany(ctx, tid)
	require.NoError(t, err)
	source, hash := one.SourceID, one.TokenSha256

	byToken := pgtest.ShippedStatement(t, "sql/share_links.sql", "GetShareLinkByTokenHash")
	key := pgtest.UniqueKeysWith(t, sharedPG.Pool(t), table, "token_sha256")
	for mode, plan := range byToken.PlanBoth(t, sharedPG.Pool(t), tid, byToken.Args(t, nil, map[string]any{"token_sha256": hash})...) {
		key.RequireProbes(t, plan, "GetShareLinkByTokenHash "+mode)
	}

	bySource := pgtest.ShippedStatement(t, "sql/share_links.sql", "ListShareLinksBySource")
	args := bySource.Args(t, nil, map[string]any{"tenant_id": tid, "kind": "invoice", "source_id": source, "page_limit": 100})
	for mode, plan := range bySource.PlanBoth(t, sharedPG.Pool(t), tid, args...) {
		assert.Equal(t, []string{"idx_documents_share_links_source"}, pgtest.IndexNames(plan), mode)
		assert.NotContains(t, plan, `"Node Type": "Sort"`, mode)
	}
}
