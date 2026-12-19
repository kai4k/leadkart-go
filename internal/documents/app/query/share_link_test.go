package query_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition/renditiontest"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink/sharelinktest"
)

var linkedAt = time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)

type blobs map[string]string

func (b blobs) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	body, ok := b[key]
	if !ok {
		return nil, 0, query.ErrObjectNotFound
	}
	return io.NopCloser(strings.NewReader(body)), int64(len(body)), nil
}

type brokenStore struct{}

var errStoreDown = errors.New("store down")

func (brokenStore) Get(context.Context, string) (io.ReadCloser, int64, error) {
	return nil, 0, errStoreDown
}

type names map[string]string

func (n names) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return n, nil
}

type reachable struct{ err error }

func (r reachable) Load(context.Context, printdoc.LoadQuery) (printdoc.Document, error) {
	return nil, r.err
}

type shareRig struct {
	renditions *renditiontest.FakeRepository
	links      *sharelinktest.FakeRepository
	store      blobs
}

// newShareRig archives one file and links to it for seven days from linkedAt.
func newShareRig(t *testing.T) (shareRig, *sharelink.ShareLink, string) {
	t.Helper()
	r := shareRig{renditions: renditiontest.NewFakeRepository(), links: sharelinktest.NewFakeRepository(), store: blobs{}}
	by := rendition.Author{MembershipID: "m1"}
	key := rendition.Key{Kind: kind.Invoice, SourceID: "s1", Variant: rendition.VariantShare}
	file, err := rendition.New("r1", "t1", key, "INV/1", 1, []byte("%PDF-1"), 1, rendition.TriggerRequested, by, linkedAt)
	require.NoError(t, err)
	require.NoError(t, r.renditions.Add(t.Context(), file))
	r.store[file.ObjectKey()] = "%PDF-1"
	token, err := sharelink.NewToken(strings.NewReader(strings.Repeat("k", 32)))
	require.NoError(t, err)
	link, err := sharelink.NewShareLink("l1", "t1", file, 7, token, by, linkedAt)
	require.NoError(t, err)
	require.NoError(t, r.links.Add(t.Context(), link))
	return r, link, token
}

func (r shareRig) open(t *testing.T, token string, now time.Time) (string, query.SharedDocumentView, error) {
	t.Helper()
	h := query.NewSharedDocumentHandler(r.links, r.renditions, r.store)
	view, err := h.Handle(t.Context(), query.SharedDocumentQuery{Token: token, Now: now})
	if err != nil {
		return "", view, err
	}
	body := view.Body
	defer func() { _ = body.Close() }()
	got, err := io.ReadAll(body)
	require.NoError(t, err)
	view.Body = nil
	return string(got), view, nil
}

func TestSharedDocument_TokenOpensItsFile(t *testing.T) {
	t.Parallel()
	r, _, token := newShareRig(t)

	body, view, err := r.open(t, token, linkedAt.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, "%PDF-1", body)
	assert.Equal(t, query.SharedDocumentView{Number: "INV/1", Kind: "invoice", Size: 6}, view)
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
		_, _, err := r.open(t, try.token, try.at)
		assert.Equal(t, query.ErrSharedDocumentNotFound, err, name)
	}
	require.NoError(t, r.links.UpdateByID(t.Context(), "t1", link.ID(), func(l *sharelink.ShareLink) (bool, error) {
		return true, l.Revoke("wrong party", rendition.Author{MembershipID: "m1"}, linkedAt)
	}))
	_, _, err := r.open(t, token, linkedAt.Add(time.Hour))
	assert.Equal(t, query.ErrSharedDocumentNotFound, err, "revoked")
}

func TestShareLinks_ListAndOne(t *testing.T) {
	t.Parallel()
	r, link, _ := newShareRig(t)
	require.NoError(t, r.links.UpdateByID(t.Context(), "t1", link.ID(), func(l *sharelink.ShareLink) (bool, error) {
		return true, l.Revoke("wrong party", rendition.Author{MembershipID: "m2"}, linkedAt)
	}))
	h := query.NewShareLinksHandler(printdoc.Loaders{kind.Invoice: reachable{}}, r.links, names{"m1": "Asha", "m2": "Ravi"})
	q := query.ShareLinksQuery{TenantID: "t1", Kind: kind.Invoice, SourceID: "s1"}

	want := query.ShareLinkView{
		ID: "l1", Variant: rendition.VariantShare, ExpiresAt: linkedAt.AddDate(0, 0, 7), CreatedAt: linkedAt,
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

func TestSharedDocument_AFileThatIsGoneLooksUnknown(t *testing.T) {
	t.Parallel()
	r, link, token := newShareRig(t)
	clear(r.store)

	_, _, err := r.open(t, token, linkedAt)
	require.ErrorIs(t, err, query.ErrSharedDocumentNotFound)
	require.ErrorIs(t, err, query.ErrObjectNotFound, "so the port can report it")
	assert.Contains(t, err.Error(), link.ID().String())
	assert.NotContains(t, err.Error(), token)
}

func TestSharedDocument_AStoreFaultIsNotANotFound(t *testing.T) {
	t.Parallel()
	r, link, token := newShareRig(t)
	h := query.NewSharedDocumentHandler(r.links, r.renditions, brokenStore{})

	_, err := h.Handle(t.Context(), query.SharedDocumentQuery{Token: token, Now: linkedAt})
	require.ErrorIs(t, err, errStoreDown)
	require.NotErrorIs(t, err, query.ErrSharedDocumentNotFound)
	assert.Contains(t, err.Error(), link.ID().String())
}
