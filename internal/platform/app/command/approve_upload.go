package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
	"github.com/leadkart/leadkart-go/internal/platform/integrationevents"
)

// ApproveUploadCommand is staff approving a bulk upload: the tier, the sale limit and the price its open contacts are verified with
// (the tier's own where omitted), and why.
type ApproveUploadCommand struct {
	UploadID           contactupload.ID
	Tier               platformlead.Tier
	SaleLimit          *int
	PriceOverridePaisa *int64
	Reason             string
	By                 unverifiedcontact.MembershipID
}

// ApproveUploadHandler records an upload's one approval: ONE aggregate, the upload, and enqueues platform.contact_upload_approved.v1
// in the same transaction. The contacts are verified by the subscriber that consumes the event, each in its own transaction, so an
// approval never holds two aggregates. A second approval is [contactupload.ErrAlreadyApproved] and sends nothing.
type ApproveUploadHandler struct {
	uow       pg.UnitOfWork
	uploads   contactupload.Repository
	tiers     TierReader
	outboxEnq OutboxEnqueuer
	now       func() time.Time
}

// NewApproveUploadHandler wires the handler.
func NewApproveUploadHandler(uow pg.UnitOfWork, uploads contactupload.Repository, tiers TierReader, outboxEnq OutboxEnqueuer, now func() time.Time) ApproveUploadHandler {
	if uow == nil || uploads == nil || tiers == nil || outboxEnq == nil || now == nil {
		panic("command: NewApproveUploadHandler all dependencies required")
	}
	return ApproveUploadHandler{uow: uow, uploads: uploads, tiers: tiers, outboxEnq: outboxEnq, now: now}
}

// Handle approves the upload.
func (h ApproveUploadHandler) Handle(ctx context.Context, cmd ApproveUploadCommand) error {
	// Judged before the tier is read, so a tier outside the closed set is refused on its field.
	if err := platformlead.CheckPublishInput(cmd.Tier, cmd.SaleLimit, cmd.PriceOverridePaisa); err != nil {
		return err
	}
	tier, err := h.tiers.GetTier(ctx, cmd.Tier)
	if err != nil {
		return fmt.Errorf("resolve tier: %w", err)
	}
	now := h.now()
	return h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		var approval contactupload.Approval
		err := h.uploads.UpdateByID(ctx, cmd.UploadID, func(u *contactupload.Upload) (bool, error) {
			if err := u.Approve(contactupload.Approval{Tier: cmd.Tier, SaleLimit: cmd.SaleLimit, PriceOverridePaisa: cmd.PriceOverridePaisa, Reason: cmd.Reason}, tier, cmd.By, now); err != nil {
				return false, err
			}
			approval = *u.Approval()
			return true, nil
		})
		if err != nil {
			return fmt.Errorf("approve upload: %w", err)
		}
		ev := integrationevents.ContactUploadApprovedV1{
			UploadID: cmd.UploadID.String(), Tier: string(approval.Tier), SaleLimit: approval.SaleLimit, PriceOverridePaisa: approval.PriceOverridePaisa, BasePricePaisa: approval.BasePricePaisa,
			Reason: approval.Reason, ByMembershipID: approval.By.String(), OccurredAtUTC: now.UTC(),
		}
		if err := h.outboxEnq.EnqueueInTx(ctx, ev); err != nil {
			return fmt.Errorf("enqueue upload-approved: %w", err)
		}
		return nil
	})
}
