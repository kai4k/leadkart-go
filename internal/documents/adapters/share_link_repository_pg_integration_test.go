//go:build integration

// SQL-CONTRACT COVERAGE for this file: documents.share_links — the round trip, the revocation and the
// two reads' plans.
//
// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.
// arch-test:raw-sql-justified — the plan gate seeds 3,000 links for five companies and one each for 5,000 more (a
// copied row would repeat its token, which is unique across companies) as the schema owner, plans the
// SHIPPED statement text, and gives every row back.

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

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestShareLinkRepository_RoundTripAndRevoke(t *testing.T) {
	tx := pg.NewTransactor(sharedPG.Pool())
	repo := adapters.NewShareLinkRepository(tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	at := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	by := rendition.Author{MembershipID: membership.ID(uuid.NewString())}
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

	// A revocation is written once: a second write finds no live row.
	require.Error(t, repo.UpdateByID(t.Context(), tid, link.ID(), func(*sharelink.ShareLink) (bool, error) { return true, nil }))
}

func TestShareLinks_ReadsUseTheirIndexes(t *testing.T) {
	const seed, renditions, table = "shl", "documents.renditions", "documents.share_links"
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })

	tid := pgtest.Company(seed, 0)
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: tid}
	seeded := `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`
	// Given back in this order: the links refer to the renditions.
	sharedPG.GiveBack(t, pgtest.Rows{Table: table, Where: seeded, Args: []any{seed}}, tail.Rows(table),
		pgtest.Rows{Table: renditions, Where: seeded, Args: []any{seed}}, tail.Rows(renditions))
	_, err = owner.Exec(ctx, `INSERT INTO documents.renditions (tenant_id, id, kind, source_id, source_version, variant, params_key,
	        number, template_version, object_key, sha256, size_bytes, page_count, trigger, rendered_at)
	   SELECT md5($1::text || CASE WHEN g < 3000 THEN g % 5 ELSE g - 2995 END)::uuid, md5($1::text || 'r' || g)::uuid, 'invoice', md5($1::text || 's' || g)::uuid, 1,
	          'share', '', 'INV/' || g, 1, 'k' || g, sha256('x'), 100, 1, 'requested', now()
	   FROM generate_series(0, 7999) g`, seed)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO documents.share_links (tenant_id, id, rendition_id, variant, kind, source_id,
	        token_sha256, expires_at, created_at, created_by_membership_id)
	   SELECT md5($1::text || CASE WHEN g < 3000 THEN g % 5 ELSE g - 2995 END)::uuid, md5($1::text || 'l' || g)::uuid, md5($1::text || 'r' || g)::uuid, 'share', 'invoice',
	          md5($1::text || 's' || g)::uuid, sha256(convert_to($1::text || g, 'UTF8')), now() + interval '7 days', now(),
	          md5($1::text || 'm')::uuid
	   FROM generate_series(0, 7999) g`, seed)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `ANALYZE documents.renditions, documents.share_links`)
	require.NoError(t, err)

	var source string
	var hash []byte
	require.NoError(t, owner.QueryRow(ctx, `SELECT source_id::text, token_sha256 FROM documents.share_links WHERE tenant_id = $1 LIMIT 1`, tid).
		Scan(&source, &hash))

	byToken := pgtest.ShippedStatement(t, "sql/share_links.sql", "GetShareLinkByTokenHash")
	key := pgtest.UniqueKeysWith(t, sharedPG.Pool(), table, "token_sha256")
	for mode, plan := range byToken.PlanBoth(t, sharedPG.Pool(), tid, byToken.Args(t, nil, map[string]any{"token_sha256": hash})...) {
		key.RequireProbes(t, plan, "GetShareLinkByTokenHash "+mode)
	}

	bySource := pgtest.ShippedStatement(t, "sql/share_links.sql", "ListShareLinksBySource")
	args := bySource.Args(t, nil, map[string]any{"tenant_id": tid, "kind": "invoice", "source_id": source, "page_limit": 100})
	for mode, plan := range bySource.PlanBoth(t, sharedPG.Pool(), tid, args...) {
		assert.Equal(t, []string{"idx_documents_share_links_source"}, pgtest.IndexNames(plan), mode)
		assert.NotContains(t, plan, `"Node Type": "Sort"`, mode)
	}
}
