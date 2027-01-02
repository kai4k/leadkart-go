package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
)

// PendingEmailChangeReader is the read model of the pending email-change requests an approver
// decides; the email-change repository satisfies it.
type PendingEmailChangeReader interface {
	ListPending(ctx context.Context, tenantID tenancy.ID, approver emailchange.Approver, pageSize int, cursor pagination.Cursor) (pagination.Page[*emailchange.Request], error)
}

// DecidableEmailChangeRequestsQuery is one page of the company's approver queue.
type DecidableEmailChangeRequestsQuery struct {
	TenantID tenancy.ID
	Actor    authority.Actor
	PageSize int
	Cursor   pagination.Cursor
}

// DecidableEmailChangeRequestsHandler is the company's approver queue (ADR 0078).
type DecidableEmailChangeRequestsHandler struct {
	uow       pg.UnitOfWork
	requests  PendingEmailChangeReader
	authority ApproverAuthorityReadModel
	now       func() time.Time
}

// NewDecidableEmailChangeRequestsHandler wires the handler.
func NewDecidableEmailChangeRequestsHandler(uow pg.UnitOfWork, requests PendingEmailChangeReader, a ApproverAuthorityReadModel, now func() time.Time) DecidableEmailChangeRequestsHandler {
	if uow == nil || requests == nil || a == nil || now == nil {
		panic("query: NewDecidableEmailChangeRequestsHandler uow, requests, authority and now required")
	}
	return DecidableEmailChangeRequestsHandler{uow: uow, requests: requests, authority: a, now: now}
}

// Handle is one page of the company's pending queue, oldest first, kept to the requests the caller
// may decide ([authority.Actor.MayManageCredentials] on the fresh actor, in ONE read transaction:
// one list and one batch of requesters per page read). A caller who may change no sign-in in the company reads
// nothing. A page may hold fewer items than pageSize while has_more is true.
func (h DecidableEmailChangeRequestsHandler) Handle(ctx context.Context, q DecidableEmailChangeRequestsQuery) (pagination.Page[EmailChangeRequestView], error) {
	out := pagination.Page[EmailChangeRequestView]{Items: []EmailChangeRequestView{}}
	if q.Actor.MayManageCredentialsIn(q.TenantID) != nil {
		return out, nil
	}
	now := h.now()
	err := h.uow.WithinTx(tenancy.WithID(ctx, tenancy.ID(q.TenantID.String())), pg.TxScopeTenant, func(ctx context.Context) error {
		fresh, err := h.authority.FreshActor(ctx, q.TenantID, q.Actor, now)
		if err != nil {
			return err
		}
		// A page the policy empties is not an answer: read on until one holds a request or the queue ends.
		for cursor := q.Cursor; ; {
			page, err := h.requests.ListPending(ctx, q.TenantID, emailchange.ApproverCompany, pagination.ClampPageSize(q.PageSize), cursor)
			if err != nil {
				return fmt.Errorf("list pending: %w", err)
			}
			out.HasMore, out.NextCursor = page.HasMore, page.NextCursor
			ids := make([]memberid.ID, 0, len(page.Items))
			for _, r := range page.Items {
				ids = append(ids, r.RequesterMembershipID())
			}
			may, err := h.authority.ManageableRequesters(ctx, q.TenantID, fresh, ids, now)
			if err != nil {
				return err
			}
			for _, r := range page.Items {
				if may[r.RequesterMembershipID()] {
					out.Items = append(out.Items, projectEmailChangeRequest(r))
				}
			}
			if len(out.Items) > 0 || !page.HasMore {
				return nil
			}
			cursor, err = pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListIdentityEmailChangeRequests, q.TenantID))
			if err != nil {
				return fmt.Errorf("next page: %w", err)
			}
		}
	})
	if errors.Is(err, authority.ErrNoAuthority) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("decidable_email_change_requests: %w", err)
	}
	return out, nil
}
