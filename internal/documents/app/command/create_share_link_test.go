package command_test

import (
	"context"
	"crypto/rand"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/documents/app/command"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink/sharelinktest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

var author = sharelink.Author{MembershipID: "m1"}

// loader stands for both ways a record is read: printing it and checking it is in reach.
type loader struct {
	err   error
	reads *int
	doc   printdoc.Header
}

func (l loader) Load(context.Context, printdoc.LoadQuery) (printdoc.Header, error) {
	return nil, l.err
}

func (l loader) Handle(context.Context, printdoc.Request) (printdoc.Header, error) {
	if l.reads != nil {
		*l.reads++
	}
	return l.doc, l.err
}

type linkRig struct {
	links  *sharelinktest.FakeRepository
	create command.CreateShareLinkHandler
	revoke command.RevokeShareLinkHandler
}

func newLinkRig(l loader) linkRig {
	r := linkRig{links: sharelinktest.NewFakeRepository()}
	r.create = command.NewCreateShareLinkHandler(l, r.links, time.Now,
		func() sharelink.ID { return sharelink.ID(uuid.NewString()) }, rand.Reader)
	r.revoke = command.NewRevokeShareLinkHandler(printdoc.Loaders{kind.Invoice: l}, r.links, time.Now)
	return r
}

func shareCommand(ttl int) command.CreateShareLinkCommand {
	return command.CreateShareLinkCommand{TenantID: "t1", Kind: kind.Invoice, SourceID: "s1", TTLDays: ttl, By: author}
}

func TestCreateShareLink_LinksToTheRecord(t *testing.T) {
	t.Parallel()
	r := newLinkRig(loader{})
	cmd := shareCommand(7)
	cmd.Params = printdoc.Params{From: "2026-04-01", To: "2026-04-30"}

	res, err := r.create.Handle(t.Context(), cmd)
	require.NoError(t, err)

	hash, ok := sharelink.HashToken(res.Token)
	require.True(t, ok)
	link, err := r.links.GetByTokenHash(t.Context(), hash)
	require.NoError(t, err)
	assert.Equal(t, res.ID, link.ID())
	assert.Equal(t, sharelink.Target{Kind: kind.Invoice, SourceID: "s1", From: "2026-04-01", To: "2026-04-30"}, link.Target())
	assert.Equal(t, res.ExpiresAt, link.ExpiresAt())
}

// statement is a document whose period the read filled in.
type statement struct{ printdoc.Header }

func (statement) Period() printdoc.Params {
	return printdoc.Params{From: "2026-04-01", To: "2027-03-25"}
}

// A link made with no period keeps the one its maker saw.
func TestCreateShareLink_PinsThePeriodThatWasRead(t *testing.T) {
	t.Parallel()
	r := newLinkRig(loader{doc: statement{}})

	res, err := r.create.Handle(t.Context(), shareCommand(7))
	require.NoError(t, err)

	hash, ok := sharelink.HashToken(res.Token)
	require.True(t, ok)
	link, err := r.links.GetByTokenHash(t.Context(), hash)
	require.NoError(t, err)
	assert.Equal(t, "2026-04-01", link.Target().From)
	assert.Equal(t, "2027-03-25", link.Target().To)
}

func TestCreateShareLink_BadTTLReadsNothing(t *testing.T) {
	t.Parallel()
	reads := 0
	r := newLinkRig(loader{reads: &reads})

	_, err := r.create.Handle(t.Context(), shareCommand(31))
	require.ErrorIs(t, err, sharelink.ErrInvalid)
	assert.Zero(t, reads)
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
	r := newLinkRig(loader{})
	res, err := r.create.Handle(t.Context(), shareCommand(7))
	require.NoError(t, err)

	require.ErrorIs(t, r.revoke.Handle(t.Context(), r.revokeCommand(res.ID, "other")), sharelink.ErrNotFound)
	require.NoError(t, r.revoke.Handle(t.Context(), r.revokeCommand(res.ID, "s1")))
	require.ErrorIs(t, r.revoke.Handle(t.Context(), r.revokeCommand(res.ID, "s1")), sharelink.ErrAlreadyRevoked)
}

// A document that is no longer printed (cancelled) still has links to end.
func TestRevokeShareLink_DocumentNoLongerPrinted(t *testing.T) {
	t.Parallel()
	r := newLinkRig(loader{})
	res, err := r.create.Handle(t.Context(), shareCommand(7))
	require.NoError(t, err)
	gone := command.NewRevokeShareLinkHandler(printdoc.Loaders{kind.Invoice: loader{err: printdoc.ErrSourceNotReady}}, r.links, time.Now)

	require.NoError(t, gone.Handle(t.Context(), r.revokeCommand(res.ID, "s1")))
}

func TestRevokeShareLink_OutOfScope(t *testing.T) {
	t.Parallel()
	r := newLinkRig(loader{})
	res, err := r.create.Handle(t.Context(), shareCommand(7))
	require.NoError(t, err)
	hidden := command.NewRevokeShareLinkHandler(printdoc.Loaders{kind.Invoice: loader{err: printdoc.ErrSourceNotFound}}, r.links, time.Now)

	require.ErrorIs(t, hidden.Handle(t.Context(), r.revokeCommand(res.ID, "s1")), printdoc.ErrSourceNotFound)
}
