package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/people/domain/signin"
)

// SignInLister reads the sign-in log.
type SignInLister interface {
	ListByMember(ctx context.Context, q signin.ListQuery) (pagination.Page[signin.SignIn], error)
}

// SignInView is one sign-in of the log.
type SignInView struct {
	SessionID, Member string
	At                time.Time
}

// SignInsHandler reads one member's sign-ins.
type SignInsHandler struct{ read SignInLister }

// NewSignInsHandler wires the handler.
func NewSignInsHandler(read SignInLister) SignInsHandler {
	if read == nil {
		panic("query: NewSignInsHandler read model required")
	}
	return SignInsHandler{read: read}
}

// Handle answers the page, newest first.
func (h SignInsHandler) Handle(ctx context.Context, q signin.ListQuery) (pagination.Page[SignInView], error) {
	page, err := h.read.ListByMember(ctx, q)
	if err != nil {
		return pagination.Page[SignInView]{}, fmt.Errorf("list sign-ins: %w", err)
	}
	out := pagination.Page[SignInView]{Items: make([]SignInView, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
	for _, s := range page.Items {
		out.Items = append(out.Items, SignInView{SessionID: s.SessionID(), Member: s.Member(), At: s.At()})
	}
	return out, nil
}
