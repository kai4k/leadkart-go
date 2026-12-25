package query_test

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file/filetest"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition/renditiontest"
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

func (r reachable) Load(context.Context, printdoc.LoadQuery) (printdoc.Document, error) {
	return nil, r.err
}

type shareRig struct {
	renditions *renditiontest.FakeRepository
	links      *sharelinktest.FakeRepository
	files      *filetest.FakeRepository
}

// newShareRig archives one file and links to it for seven days from linkedAt.
func newShareRig(t *testing.T) (shareRig, *sharelink.ShareLink, string) {
	t.Helper()
	r := shareRig{renditions: renditiontest.NewFakeRepository(), links: sharelinktest.NewFakeRepository(), files: filetest.NewFakeRepository()}
	by := rendition.Author{MembershipID: "m1"}
	key := rendition.Key{Kind: kind.Invoice, SourceID: "s1", Variant: rendition.VariantShare}
	file, err := rendition.New("r1", "t1", key, "INV/1", 1, []byte("<p>INV/1"), rendition.TriggerRequested, by, linkedAt)
	require.NoError(t, err)
	require.NoError(t, r.renditions.Add(t.Context(), file))
	token, err := sharelink.NewToken(strings.NewReader(strings.Repeat("k", 32)))
	require.NoError(t, err)
	link, err := sharelink.NewShareLink("l1", "t1", file, 7, token, by, linkedAt)
	require.NoError(t, err)
	require.NoError(t, r.links.Add(t.Context(), link))
	return r, link, token
}

func (r shareRig) open(t *testing.T, token string, now time.Time) (string, query.SharedDocumentView, error) {
	t.Helper()
	h := query.NewSharedDocumentHandler(r.links, r.renditions, r.files)
	view, err := h.Handle(t.Context(), query.SharedDocumentQuery{Token: token, Now: now})
	got := string(view.HTML)
	view.HTML = nil
	return got, view, err
}

func TestSharedDocument_TokenOpensItsFile(t *testing.T) {
	t.Parallel()
	r, _, token := newShareRig(t)

	body, view, err := r.open(t, token, linkedAt.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, "<p>INV/1", body)
	assert.Equal(t, query.SharedDocumentView{Kind: "invoice"}, view)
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

func TestSharedDocument_APictureThatIsGoneLooksUnknown(t *testing.T) {
	t.Parallel()
	r, link, token := newShareRig(t)
	gone, err := rendition.New("r2", "t1", rendition.Key{Kind: kind.Invoice, SourceID: "s2", Variant: rendition.VariantShare},
		"INV/2", 1, []byte(`<img src="file:019a0000-0000-7000-8000-000000000001">`), rendition.TriggerRequested,
		rendition.Author{MembershipID: "m1"}, linkedAt)
	require.NoError(t, err)
	require.NoError(t, r.renditions.Add(t.Context(), gone))
	other, err := sharelink.NewToken(strings.NewReader(strings.Repeat("j", 32)))
	require.NoError(t, err)
	broken, err := sharelink.NewShareLink("l2", "t1", gone, 7, other, rendition.Author{MembershipID: "m1"}, linkedAt)
	require.NoError(t, err)
	require.NoError(t, r.links.Add(t.Context(), broken))

	_, _, err = r.open(t, other, linkedAt)
	require.ErrorIs(t, err, query.ErrSharedDocumentNotFound)
	require.ErrorIs(t, err, file.ErrNotFound, "so the port can report it")
	assert.NotContains(t, err.Error(), other)
	_, _, err = r.open(t, token, linkedAt)
	require.NoError(t, err, "the link %s is untouched", link.ID())
}
