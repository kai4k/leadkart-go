package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customerlicence"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// ErrCustomerClosed refuses a quotation for a customer whose conversion is being undone or was undone.
var ErrCustomerClosed = errors.New("orders: the customer is not active")

// CloseRefusedHasCommerce is the reason a customer with a quotation, order, receivable or money cannot be closed.
const CloseRefusedHasCommerce = "has_commerce"

// CustomerStandingReader is what quoting and confirming read about a customer.
type CustomerStandingReader interface {
	// LockMoney takes the customer's money lock for the rest of the transaction, so a close and a new quotation queue.
	LockMoney(ctx context.Context, tenantID tenancy.ID, leadID string) error
	IsClosed(ctx context.Context, tenantID tenancy.ID, leadID string) (bool, error)
	Licences(ctx context.Context, tenantID tenancy.ID, leadID string) ([]customerlicence.Licence, error)
}

// CustomerStandingStore is the write side, fed by CRM's events.
type CustomerStandingStore interface {
	CustomerStandingReader
	HasCommerce(ctx context.Context, tenantID tenancy.ID, leadID string) (bool, error)
	Close(ctx context.Context, tenantID tenancy.ID, leadID string, at time.Time) error
	// Reopen opens a customer closed before convertedAt.
	Reopen(ctx context.Context, tenantID tenancy.ID, leadID string, convertedAt time.Time) error
	// StoreLicences keeps the set unless a newer one is stored.
	StoreLicences(ctx context.Context, tenantID tenancy.ID, leadID string, licences []customerlicence.Licence, at time.Time) error
}

// CustomerStanding applies CRM's facts about a customer.
type CustomerStanding struct {
	uow      pg.UnitOfWork
	store    CustomerStandingStore
	enqueuer OutboxEnqueuer
	now      func() time.Time
}

// NewCustomerStanding wires the handler.
func NewCustomerStanding(uow pg.UnitOfWork, store CustomerStandingStore, enqueuer OutboxEnqueuer, now func() time.Time) CustomerStanding {
	if uow == nil || store == nil || enqueuer == nil || now == nil {
		panic("command: NewCustomerStanding uow, store, enqueuer and clock required")
	}
	return CustomerStanding{uow: uow, store: store, enqueuer: enqueuer, now: now}
}

// Close closes the customer when it has no commerce, else refuses; either way it answers with an event.
func (h CustomerStanding) Close(ctx context.Context, tenantID tenancy.ID, tenant, lead, requestedBy uuid.UUID) error {
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.store.LockMoney(ctx, tenantID, lead.String()); err != nil {
			return err
		}
		has, err := h.store.HasCommerce(ctx, tenantID, lead.String())
		if err != nil {
			return err
		}
		now := h.now().UTC()
		if has {
			return h.enqueuer.EnqueueInTx(ctx, integrationevents.OrdersCustomerAccountCloseRefusedV1{
				LeadID: lead, TenantIDClaim: tenant, Reason: CloseRefusedHasCommerce, OccurredAtUTC: now,
			})
		}
		if err := h.store.Close(ctx, tenantID, lead.String(), now); err != nil {
			return err
		}
		return h.enqueuer.EnqueueInTx(ctx, integrationevents.OrdersCustomerAccountClosedV1{
			LeadID: lead, TenantIDClaim: tenant, RequestedByMembershipID: requestedBy, OccurredAtUTC: now,
		})
	})
	if err != nil {
		return fmt.Errorf("orders close customer: %w", err)
	}
	return nil
}

// Reopen opens a customer converted again.
func (h CustomerStanding) Reopen(ctx context.Context, tenantID tenancy.ID, leadID string, convertedAt time.Time) error {
	if err := h.store.Reopen(ctx, tenantID, leadID, convertedAt); err != nil {
		return fmt.Errorf("orders reopen customer: %w", err)
	}
	return nil
}

// ApplyLicences replaces the replicated licences.
func (h CustomerStanding) ApplyLicences(ctx context.Context, tenantID tenancy.ID, leadID string, licences []customerlicence.Licence, at time.Time) error {
	if err := h.store.StoreLicences(ctx, tenantID, leadID, licences, at); err != nil {
		return fmt.Errorf("orders apply licences: %w", err)
	}
	return nil
}
