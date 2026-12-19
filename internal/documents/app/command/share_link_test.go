package command_test

import (
	"crypto/rand"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink/sharelinktest"
)

var author = rendition.Author{MembershipID: "m1"}

type linkRig struct {
	rig
	links  *sharelinktest.FakeRepository
	create command.CreateShareLinkHandler
	revoke command.RevokeShareLinkHandler
}

func newLinkRig(l loader) linkRig {
	r := linkRig{rig: newRig(l, nil, false), links: sharelinktest.NewFakeRepository()}
	r.create = command.NewCreateShareLinkHandler(r.handler, r.links, time.Now,
		func() sharelink.ID { return sharelink.ID(uuid.NewString()) }, rand.Reader)
	r.revoke = command.NewRevokeShareLinkHandler(printdoc.Loaders{kind.Invoice: l}, r.links, time.Now)
	return r
}

func shareCommand(ttl int) command.CreateShareLinkCommand {
	return command.CreateShareLinkCommand{TenantID: "t1", Kind: kind.Invoice, SourceID: "s1", TTLDays: ttl, By: author}
}

func TestCreateShareLink_LinksToTheShareCopy(t *testing.T) {
	t.Parallel()
	r := newLinkRig(loader{doc: sample{labels: three}})

	res, err := r.create.Handle(t.Context(), shareCommand(7))
	require.NoError(t, err)

	hash, ok := sharelink.HashToken(res.Token)
	require.True(t, ok)
	link, err := r.links.GetByTokenHash(t.Context(), hash)
	require.NoError(t, err)
	assert.Equal(t, res.ID, link.ID())
	assert.Equal(t, rendition.VariantShare, link.Variant())
	assert.Equal(t, res.ExpiresAt, link.ExpiresAt())
}

func TestCreateShareLink_BadTTLPrintsNothing(t *testing.T) {
	t.Parallel()
	r := newLinkRig(loader{doc: sample{}})

	_, err := r.create.Handle(t.Context(), shareCommand(31))
	require.ErrorIs(t, err, sharelink.ErrInvalid)
	assert.Zero(t, r.printer.converted)
}

func TestCreateShareLink_UnreachableDocumentMakesNoLink(t *testing.T) {
	t.Parallel()
	r := newLinkRig(loader{err: printdoc.ErrSourceNotFound})

	_, err := r.create.Handle(t.Context(), shareCommand(7))
	require.ErrorIs(t, err, printdoc.ErrSourceNotFound)
	links, err := r.links.ListBySource(t.Context(), "t1", kind.Invoice, "s1", sharelink.ListLimit)
	require.NoError(t, err)
	assert.Empty(t, links)
}

func (r linkRig) revokeCommand(id sharelink.ID, source string) command.RevokeShareLinkCommand {
	return command.RevokeShareLinkCommand{
		TenantID: "t1", Kind: kind.Invoice, SourceID: source, LinkID: id, Reason: "sent to the wrong party", By: author,
	}
}

func TestRevokeShareLink(t *testing.T) {
	t.Parallel()
	r := newLinkRig(loader{doc: sample{}})
	res, err := r.create.Handle(t.Context(), shareCommand(7))
	require.NoError(t, err)

	require.ErrorIs(t, r.revoke.Handle(t.Context(), r.revokeCommand(res.ID, "other")), sharelink.ErrNotFound)
	require.NoError(t, r.revoke.Handle(t.Context(), r.revokeCommand(res.ID, "s1")))
	require.ErrorIs(t, r.revoke.Handle(t.Context(), r.revokeCommand(res.ID, "s1")), sharelink.ErrAlreadyRevoked)
}

// A document that is no longer printed (cancelled) still has links to end.
func TestRevokeShareLink_DocumentNoLongerPrinted(t *testing.T) {
	t.Parallel()
	r := newLinkRig(loader{doc: sample{}})
	res, err := r.create.Handle(t.Context(), shareCommand(7))
	require.NoError(t, err)
	gone := command.NewRevokeShareLinkHandler(printdoc.Loaders{kind.Invoice: loader{err: printdoc.ErrSourceNotReady}}, r.links, time.Now)

	require.NoError(t, gone.Handle(t.Context(), r.revokeCommand(res.ID, "s1")))
}

func TestRevokeShareLink_OutOfScope(t *testing.T) {
	t.Parallel()
	r := newLinkRig(loader{doc: sample{}})
	res, err := r.create.Handle(t.Context(), shareCommand(7))
	require.NoError(t, err)
	hidden := command.NewRevokeShareLinkHandler(printdoc.Loaders{kind.Invoice: loader{err: printdoc.ErrSourceNotFound}}, r.links, time.Now)

	require.ErrorIs(t, hidden.Handle(t.Context(), r.revokeCommand(res.ID, "s1")), printdoc.ErrSourceNotFound)
}
