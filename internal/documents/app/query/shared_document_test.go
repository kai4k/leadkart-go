package query_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink/sharelinktest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"time"
)

var linkedAt = time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)

type names map[string]string

func (n names) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return n, nil
}

type reachable struct{ err error }

func (r reachable) Load(_ context.Context, q printdoc.LoadQuery) (printdoc.Header, error) {
	if r.err != nil {
		return nil, r.err
	}
	return &printdoc.Sheet{Meta: printdoc.Meta{Number: "INV/1", Title: q.SourceID, Date: q.Params.From}}, nil
}

type noLabels struct{}

func (noLabels) CopyLabels(context.Context, tenancy.ID, kind.Slug) ([]string, error) { return nil, nil }

type shareRig struct{ links *sharelinktest.FakeRepository }

// newShareRig links to an invoice for seven days from linkedAt.
func newShareRig(t *testing.T) (shareRig, *sharelink.ShareLink, string) {
	t.Helper()
	r := shareRig{links: sharelinktest.NewFakeRepository()}
	token, err := sharelink.NewToken(strings.NewReader(strings.Repeat("k", 32)))
	require.NoError(t, err)
	link, err := sharelink.NewShareLink("l1", "t1", sharelink.Target{Kind: kind.Invoice, SourceID: "s1", From: "2026-04-01"},
		7, token, sharelink.Author{MembershipID: "m1"}, linkedAt)
	require.NoError(t, err)
	require.NoError(t, r.links.Add(t.Context(), link))
	return r, link, token
}

func (r shareRig) open(t *testing.T, token string, now time.Time, loader reachable) (printdoc.Header, error) {
	t.Helper()
	documents := query.NewPrintDocumentHandler(
		kind.Registry{kind.Invoice: {Slug: kind.Invoice, LayoutVersion: 1}}, printdoc.Loaders{kind.Invoice: loader}, noLabels{})
	return query.NewSharedDocumentHandler(r.links, documents).Handle(t.Context(), query.SharedDocumentQuery{Token: token, Now: now})
}

func TestSharedDocument_TokenOpensItsRecord(t *testing.T) {
	t.Parallel()
	r, _, token := newShareRig(t)

	doc, err := r.open(t, token, linkedAt.Add(time.Hour), reachable{})
	require.NoError(t, err)
	assert.Equal(t, printdoc.Meta{Number: "INV/1", Title: "s1", Date: "2026-04-01"}, doc.Head().Meta)
}

func TestSharedDocument_UnknownExpiredRevokedLookAlike(t *testing.T) {
	t.Parallel()
	r, link, token := newShareRig(t)

	for name, try := range map[string]struct {
		token string
		at    time.Time
	}{
		"malformed": {"nope", linkedAt},
		"unknown":   {strings.Repeat("A", 43), linkedAt},
		"expired":   {token, linkedAt.AddDate(0, 0, 7)},
	} {
		_, err := r.open(t, try.token, try.at, reachable{})
		assert.Equal(t, query.ErrSharedDocumentNotFound, err, name)
	}
	require.NoError(t, r.links.UpdateByID(t.Context(), "t1", link.ID(), func(l *sharelink.ShareLink) (bool, error) {
		return true, l.Revoke("wrong party", sharelink.Author{MembershipID: "m1"}, linkedAt)
	}))
	_, err := r.open(t, token, linkedAt.Add(time.Hour), reachable{})
	assert.Equal(t, query.ErrSharedDocumentNotFound, err, "revoked")
}

func TestShareLinks_ListAndOne(t *testing.T) {
	t.Parallel()
	r, link, _ := newShareRig(t)
	require.NoError(t, r.links.UpdateByID(t.Context(), "t1", link.ID(), func(l *sharelink.ShareLink) (bool, error) {
		return true, l.Revoke("wrong party", sharelink.Author{MembershipID: "m2"}, linkedAt)
	}))
	h := query.NewShareLinksHandler(printdoc.Loaders{kind.Invoice: reachable{}}, r.links, names{"m1": "Asha", "m2": "Ravi"})
	q := query.ShareLinksQuery{TenantID: "t1", Kind: kind.Invoice, SourceID: "s1"}

	want := query.ShareLinkView{
		ID: "l1", ExpiresAt: linkedAt.AddDate(0, 0, 7), CreatedAt: linkedAt,
		CreatedByName: "Asha", RevokedAt: linkedAt, RevokeReason: "wrong party", RevokedByName: "Ravi",
	}
	res, err := h.Handle(t.Context(), q)
	require.NoError(t, err)
	assert.Equal(t, query.ShareLinksResult{Items: []query.ShareLinkView{want}}, res)
	one, err := h.One(t.Context(), q, link.ID())
	require.NoError(t, err)
	assert.Equal(t, want, one)

	q.SourceID = "other"
	_, err = h.One(t.Context(), q, link.ID())
	require.ErrorIs(t, err, sharelink.ErrNotFound)
}

func TestShareLinks_OutOfScope(t *testing.T) {
	t.Parallel()
	r, _, _ := newShareRig(t)
	h := query.NewShareLinksHandler(printdoc.Loaders{kind.Invoice: reachable{err: printdoc.ErrSourceNotFound}}, r.links, names{})

	_, err := h.Handle(t.Context(), query.ShareLinksQuery{TenantID: "t1", Kind: kind.Invoice, SourceID: "s1"})
	require.ErrorIs(t, err, printdoc.ErrSourceNotFound)
}

func TestSharedDocument_ARecordThatNoLongerPrintsLooksUnknown(t *testing.T) {
	t.Parallel()
	r, link, token := newShareRig(t)

	_, err := r.open(t, token, linkedAt, reachable{err: printdoc.ErrSourceNotReady})
	require.ErrorIs(t, err, query.ErrSharedDocumentNotFound)
	require.ErrorIs(t, err, printdoc.ErrSourceNotReady, "so the port can report it")
	assert.Contains(t, err.Error(), link.ID().String())
	assert.NotContains(t, err.Error(), token)
}

var errDown = errors.New("database down")

func TestSharedDocument_AReadFaultIsNotANotFound(t *testing.T) {
	t.Parallel()
	r, link, token := newShareRig(t)

	_, err := r.open(t, token, linkedAt, reachable{err: errDown})
	require.ErrorIs(t, err, errDown)
	require.NotErrorIs(t, err, query.ErrSharedDocumentNotFound)
	assert.Contains(t, err.Error(), link.ID().String())
}
