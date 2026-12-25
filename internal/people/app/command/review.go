package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/domain/perfreview"
)

type reviewDeps struct {
	repo   perfreview.Repository
	now    func() time.Time
	newID  func() perfreview.ID
	offset int
}

func newReviewDeps(repo perfreview.Repository, now func() time.Time, newID func() perfreview.ID, offsetMinutes int) reviewDeps {
	if repo == nil || now == nil || newID == nil {
		panic("command: review dependencies required")
	}
	return reviewDeps{repo: repo, now: now, newID: newID, offset: offsetMinutes}
}

// CreateReviewHandler drafts a month.
type CreateReviewHandler struct{ d reviewDeps }

// NewCreateReviewHandler wires the handler.
func NewCreateReviewHandler(repo perfreview.Repository, now func() time.Time, newID func() perfreview.ID, offsetMinutes int) CreateReviewHandler {
	return CreateReviewHandler{d: newReviewDeps(repo, now, newID, offsetMinutes)}
}

// CreateReviewCommand drafts one member's month; the port has checked the reviewer's reach.
type CreateReviewCommand struct {
	TenantID         tenancy.ID
	Member, Reviewer string
	Month            time.Time
	Content          perfreview.Content
}

// Handle stores a draft.
func (h CreateReviewHandler) Handle(ctx context.Context, cmd CreateReviewCommand) (perfreview.ID, error) {
	now := h.d.now()
	review, err := perfreview.New(h.d.newID(), cmd.TenantID, cmd.Member, cmd.Reviewer, cmd.Month, expiry.BusinessDay(now, h.d.offset), cmd.Content, now)
	if err != nil {
		return "", fmt.Errorf("create review: %w", err)
	}
	if err := h.d.repo.Add(ctx, review); err != nil {
		return "", fmt.Errorf("create review: %w", err)
	}
	return review.Snapshot().ID, nil
}

// EditReviewHandler rewrites a review.
type EditReviewHandler struct{ d reviewDeps }

// NewEditReviewHandler wires the handler.
func NewEditReviewHandler(repo perfreview.Repository, now func() time.Time, newID func() perfreview.ID, offsetMinutes int) EditReviewHandler {
	return EditReviewHandler{d: newReviewDeps(repo, now, newID, offsetMinutes)}
}

// EditReviewCommand rewrites the content.
type EditReviewCommand struct {
	TenantID tenancy.ID
	ID       perfreview.ID
	Actor    string
	Content  perfreview.Content
}

// Handle changes an unacknowledged review.
func (h EditReviewHandler) Handle(ctx context.Context, cmd EditReviewCommand) error {
	err := h.d.repo.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(x *perfreview.Review) (bool, error) {
		if err := x.WritableBy(cmd.Actor); err != nil {
			return false, err
		}
		return true, x.Edit(cmd.Content, h.d.now())
	})
	if err != nil {
		return fmt.Errorf("edit review: %w", err)
	}
	return nil
}

// ShareReviewHandler shows a draft to its member.
type ShareReviewHandler struct{ d reviewDeps }

// NewShareReviewHandler wires the handler.
func NewShareReviewHandler(repo perfreview.Repository, now func() time.Time, newID func() perfreview.ID, offsetMinutes int) ShareReviewHandler {
	return ShareReviewHandler{d: newReviewDeps(repo, now, newID, offsetMinutes)}
}

// ShareReviewCommand shows a draft to its member.
type ShareReviewCommand struct {
	TenantID tenancy.ID
	ID       perfreview.ID
	Actor    string
}

// Handle is a no-op on a review already shared.
func (h ShareReviewHandler) Handle(ctx context.Context, cmd ShareReviewCommand) error {
	err := h.d.repo.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(x *perfreview.Review) (bool, error) {
		if err := x.WritableBy(cmd.Actor); err != nil {
			return false, err
		}
		return x.Share(h.d.now())
	})
	if err != nil {
		return fmt.Errorf("share review: %w", err)
	}
	return nil
}

// AcknowledgeReviewHandler records the member's receipt.
type AcknowledgeReviewHandler struct{ d reviewDeps }

// NewAcknowledgeReviewHandler wires the handler.
func NewAcknowledgeReviewHandler(repo perfreview.Repository, now func() time.Time, newID func() perfreview.ID, offsetMinutes int) AcknowledgeReviewHandler {
	return AcknowledgeReviewHandler{d: newReviewDeps(repo, now, newID, offsetMinutes)}
}

// AcknowledgeReviewCommand is the member's own receipt of a shared review.
type AcknowledgeReviewCommand struct {
	TenantID    tenancy.ID
	ID          perfreview.ID
	By, Comment string
}

// Handle locks the review.
func (h AcknowledgeReviewHandler) Handle(ctx context.Context, cmd AcknowledgeReviewCommand) error {
	err := h.d.repo.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(x *perfreview.Review) (bool, error) {
		return true, x.Acknowledge(cmd.By, cmd.Comment, h.d.now())
	})
	if err != nil {
		return fmt.Errorf("acknowledge review: %w", err)
	}
	return nil
}
