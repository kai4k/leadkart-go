package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
)

// ErrBankAccountNotFound is returned when a slip names a bank account the company does not have. Map to 422.
var ErrBankAccountNotFound = errors.New("orders deposit slip: bank account not found")

// ErrBankAccountInactive is returned when a slip names a deactivated bank account. Map to 422.
var ErrBankAccountInactive = errors.New("orders deposit slip: bank account is inactive")

// ErrChequeNotInHand is returned when a cheque put on a slip is not in hand (already deposited, cleared,
// bounced or handed back). Map to 409.
var ErrChequeNotInHand = errors.New("orders deposit slip: a cheque on the slip is not in hand")

// BankAccountInfo is what a slip needs of a company bank account.
type BankAccountInfo struct {
	// Label is what the slip prints for the account.
	Label  string
	Active bool
}

// BankAccountReader answers the company's bank accounts. Orders cannot read the company settings schema,
// so the composition root binds it to the company settings query.
type BankAccountReader interface {
	// BankAccount returns the account or [ErrBankAccountNotFound].
	BankAccount(ctx context.Context, tenantID tenancy.ID, id string) (BankAccountInfo, error)
	// BankLines returns the account as a deposit slip prints it, with its full number.
	BankLines(ctx context.Context, tenantID tenancy.ID, id string) (invoice.Bank, error)
}

// slipLines locks the cheques a slip names, in id order (every writer locks cheques in id order, so two
// slips over the same cheques queue instead of deadlocking), and refuses one that is not in hand. The caller
// holds their customers' money locks ([lockSlipMoney]).
func slipLines(ctx context.Context, cheques cheque.Repository, tid tenancy.ID, chequeIDs []string) ([]depositslip.Line, error) {
	ids := slices.Clone(chequeIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	lines := make([]depositslip.Line, 0, len(ids))
	for _, id := range ids {
		err := cheques.UpdateByID(ctx, tid, cheque.ID(id), func(c *cheque.Cheque) (bool, error) {
			if c.State() != cheque.StateInHand {
				return false, ErrChequeNotInHand
			}
			lines = append(lines, depositslip.Line{ChequeID: id, AmountPaise: c.AmountPaise()})
			return false, nil
		})
		if err != nil {
			return nil, err
		}
	}
	return lines, nil
}

// lockSlipMoney takes the money lock of every customer whose cheque a slip names, before any cheque row is locked
// (plan 2 Task 3, F16): the cheques are read unlocked in one batch (a cheque's customer never changes) and the locks
// taken in ascending lead id, so two slips over the same customers, or a slip and a single-cheque writer (its customer's
// lock, then its cheque), queue instead of deadlocking. An id that names no cheque takes no lock (the cheque's own read
// refuses it later).
func lockSlipMoney(ctx context.Context, money MoneyLocker, cheques cheque.Repository, tid tenancy.ID, chequeIDs []string) error {
	ids := make([]cheque.ID, len(chequeIDs))
	for i, id := range chequeIDs {
		ids[i] = cheque.ID(id)
	}
	found, err := cheques.ListByIDs(ctx, tid, ids)
	if err != nil {
		return fmt.Errorf("read the cheques on the slip: %w", err)
	}
	leads := make([]string, len(found))
	for i, c := range found {
		leads[i] = c.CustomerLeadID()
	}
	if err := money.LockMoneyOfMany(ctx, tid, leads); err != nil {
		return fmt.Errorf("lock the customers' money: %w", err)
	}
	return nil
}

// lineIDs is the cheque ids of a slip's lines.
func lineIDs(lines []depositslip.Line) []string {
	ids := make([]string, len(lines))
	for i, l := range lines {
		ids[i] = l.ChequeID
	}
	return ids
}

// lockSlipCheques takes the row lock of every cheque on a slip, in id order, after the customers' money locks
// ([lockSlipMoney]): every multi-cheque writer locks cheques in id order, so two of them queue instead of deadlocking.
func lockSlipCheques(ctx context.Context, cheques cheque.Repository, tid tenancy.ID, lines []depositslip.Line) error {
	ids := lineIDs(lines)
	slices.Sort(ids)
	for _, id := range ids {
		if err := cheques.UpdateByID(ctx, tid, cheque.ID(id), func(*cheque.Cheque) (bool, error) { return false, nil }); err != nil {
			return fmt.Errorf("lock a cheque on the slip: %w", err)
		}
	}
	return nil
}

// CreateDepositSlipCommand makes a draft slip for a bank account with the in-hand cheques to deposit
// (orders.cheques.reconcile).
type CreateDepositSlipCommand struct {
	TenantID      tenancy.ID
	BankAccountID string
	ChequeIDs     []string
	By            memberid.ID
}

// CreateDepositSlipHandler makes a slip; the number is gapless (DS-0001) and commits with the slip.
type CreateDepositSlipHandler struct {
	uow     pg.UnitOfWork
	money   MoneyLocker
	slips   depositslip.Repository
	cheques cheque.Repository
	banks   BankAccountReader
	numbers documentnumber.Allocator
	now     func() time.Time
	newID   func() depositslip.ID
}

// NewCreateDepositSlipHandler wires the handler.
func NewCreateDepositSlipHandler(uow pg.UnitOfWork, money MoneyLocker, slips depositslip.Repository, cheques cheque.Repository, banks BankAccountReader, numbers documentnumber.Allocator, now func() time.Time, newID func() depositslip.ID) CreateDepositSlipHandler {
	if money == nil || banks == nil || numbers == nil || newID == nil {
		panic("command: NewCreateDepositSlipHandler money lock, banks, numbers and newID required")
	}
	if now == nil {
		panic("NewCreateDepositSlipHandler requires a clock")
	}
	return CreateDepositSlipHandler{uow: uow, money: money, slips: slips, cheques: cheques, banks: banks, numbers: numbers, now: now, newID: newID}
}

// Handle returns the new slip's id. [ErrBankAccountNotFound], [ErrBankAccountInactive], [ErrChequeNotInHand],
// [depositslip.ErrChequeOnOpenSlip] and [depositslip.ErrInvalid] are the caller's answers.
func (h CreateDepositSlipHandler) Handle(ctx context.Context, cmd CreateDepositSlipCommand) (depositslip.ID, error) {
	if cmd.TenantID == "" {
		return "", errors.New("orders create_deposit_slip: tenant id required")
	}
	var id depositslip.ID
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		bank, err := h.banks.BankAccount(ctx, cmd.TenantID, cmd.BankAccountID)
		if err != nil {
			return err
		}
		if !bank.Active {
			return ErrBankAccountInactive
		}
		if err := lockSlipMoney(ctx, h.money, h.cheques, cmd.TenantID, cmd.ChequeIDs); err != nil {
			return err
		}
		lines, err := slipLines(ctx, h.cheques, cmd.TenantID, cmd.ChequeIDs)
		if err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, documentnumber.KindDepositSlip)
		if err != nil {
			return fmt.Errorf("allocate the slip number: %w", err)
		}
		now := h.now().UTC()
		s, err := depositslip.NewSlip(depositslip.NewInput{
			ID: h.newID(), TenantID: cmd.TenantID, NumberSeq: seq, BankAccountID: cmd.BankAccountID, BankLabel: bank.Label, CreatedBy: cmd.By, Now: now,
		})
		if err != nil {
			return err
		}
		if err := s.ReplaceCheques(lines, now); err != nil {
			return err
		}
		id = s.ID()
		return h.slips.Add(ctx, s)
	})
	if err != nil {
		return "", fmt.Errorf("orders create_deposit_slip: %w", err)
	}
	return id, nil
}

// SetDepositSlipChequesCommand replaces the cheques on a draft slip (orders.cheques.reconcile).
type SetDepositSlipChequesCommand struct {
	TenantID  tenancy.ID
	SlipID    depositslip.ID
	ChequeIDs []string
}

// SetDepositSlipChequesHandler changes the cheques of a draft slip.
type SetDepositSlipChequesHandler struct {
	uow     pg.UnitOfWork
	money   MoneyLocker
	slips   depositslip.Repository
	cheques cheque.Repository
	now     func() time.Time
}

// NewSetDepositSlipChequesHandler wires the handler.
func NewSetDepositSlipChequesHandler(uow pg.UnitOfWork, money MoneyLocker, slips depositslip.Repository, cheques cheque.Repository, now func() time.Time) SetDepositSlipChequesHandler {
	if money == nil {
		panic("command: NewSetDepositSlipChequesHandler needs the money lock")
	}
	if now == nil {
		panic("NewSetDepositSlipChequesHandler requires a clock")
	}
	return SetDepositSlipChequesHandler{uow: uow, money: money, slips: slips, cheques: cheques, now: now}
}

// Handle replaces the cheques. A cheque already on this slip may stay (it is in hand until the slip is deposited).
func (h SetDepositSlipChequesHandler) Handle(ctx context.Context, cmd SetDepositSlipChequesCommand) error {
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.slips.UpdateByID(ctx, cmd.TenantID, cmd.SlipID, func(s *depositslip.Slip) (bool, error) {
			if err := lockSlipMoney(ctx, h.money, h.cheques, cmd.TenantID, cmd.ChequeIDs); err != nil {
				return false, err
			}
			lines, err := slipLines(ctx, h.cheques, cmd.TenantID, cmd.ChequeIDs)
			if err != nil {
				return false, err
			}
			if err := s.ReplaceCheques(lines, h.now().UTC()); err != nil {
				return false, err
			}
			return true, nil
		})
	})
	if err != nil {
		return fmt.Errorf("orders set_deposit_slip_cheques: %w", err)
	}
	return nil
}

// DepositSlipCommand puts a draft slip to the bank (orders.cheques.reconcile): every cheque on it is deposited.
type DepositSlipCommand struct {
	TenantID tenancy.ID
	SlipID   depositslip.ID
	On       time.Time // zero = the business date
}

// DepositSlipHandler deposits a slip and every cheque on it in one transaction. A cheque that cannot be
// deposited (its date has not arrived, or it is stale) refuses the whole slip: nothing changes.
type DepositSlipHandler struct {
	uow     pg.UnitOfWork
	money   MoneyLocker
	slips   depositslip.Repository
	cheques cheque.Repository
	parties InvoicePartiesReader
	banks   BankAccountReader
	clock   businessClock
}

// NewDepositSlipHandler wires the handler.
func NewDepositSlipHandler(uow pg.UnitOfWork, money MoneyLocker, slips depositslip.Repository, cheques cheque.Repository, parties InvoicePartiesReader, banks BankAccountReader, terms InvoiceTermsReader, now func() time.Time) DepositSlipHandler {
	if money == nil || parties == nil || banks == nil {
		panic("command: NewDepositSlipHandler money lock, parties and banks required")
	}
	return DepositSlipHandler{uow: uow, money: money, slips: slips, cheques: cheques, parties: parties, banks: banks, clock: newBusinessClock(terms, now)}
}

// Handle deposits the slip. [depositslip.ErrNotDraft], [cheque.ErrNotDue] and [cheque.ErrStale] are the caller's answers.
func (h DepositSlipHandler) Handle(ctx context.Context, cmd DepositSlipCommand) error {
	on, err := h.clock.dayOr(ctx, cmd.TenantID, cmd.On)
	if err != nil {
		return fmt.Errorf("orders deposit_slip: %w", err)
	}
	printed, err := h.printed(ctx, cmd, on)
	if err != nil {
		return fmt.Errorf("orders deposit_slip: %w", err)
	}
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.slips.UpdateByID(ctx, cmd.TenantID, cmd.SlipID, func(s *depositslip.Slip) (bool, error) {
			if err := s.Deposit(on, printed, h.clock.now().UTC()); err != nil {
				return false, err
			}
			if err := lockSlipMoney(ctx, h.money, h.cheques, cmd.TenantID, lineIDs(s.Lines())); err != nil {
				return false, err
			}
			if err := lockSlipCheques(ctx, h.cheques, cmd.TenantID, s.Lines()); err != nil {
				return false, err
			}
			for _, l := range s.Lines() { // every cheque is locked already: the order of this walk is free
				if err := h.cheques.UpdateByID(ctx, cmd.TenantID, cheque.ID(l.ChequeID), func(c *cheque.Cheque) (bool, error) {
					return true, c.Deposit(on)
				}); err != nil {
					return false, err
				}
			}
			return true, nil
		})
	})
	if err != nil {
		return fmt.Errorf("orders deposit_slip: %w", err)
	}
	return nil
}

// printed reads the company and the slip's account as day on prints them. Both come over their own connections, so
// they are read before the transaction; a slip's account never changes.
func (h DepositSlipHandler) printed(ctx context.Context, cmd DepositSlipCommand, on time.Time) (depositslip.Printed, error) {
	s, err := h.slips.GetByID(ctx, cmd.TenantID, cmd.SlipID)
	if err != nil {
		return depositslip.Printed{}, err
	}
	account, err := h.banks.BankLines(ctx, cmd.TenantID, s.BankAccountID())
	if err != nil {
		return depositslip.Printed{}, fmt.Errorf("read the account: %w", err)
	}
	seller, err := h.parties.SellerBlock(ctx, cmd.TenantID, on)
	if err != nil {
		return depositslip.Printed{}, fmt.Errorf("read the company: %w", err)
	}
	return depositslip.Printed{Seller: seller, Account: account}, nil
}

// ClearDepositSlipCommand clears the whole slip but the named cheques (orders.cheques.reconcile).
type ClearDepositSlipCommand struct {
	TenantID tenancy.ID
	SlipID   depositslip.ID
	On       time.Time // zero = the business date
	// ExceptChequeIDs stay deposited (the accountant bounces or clears them one by one).
	ExceptChequeIDs []string
	By              memberid.ID
}

// ClearDepositSlipHandler clears every deposited cheque of a slip but the excepted ones, writing the
// payments of each, in one transaction. A cheque that is no longer deposited is skipped.
type ClearDepositSlipHandler struct {
	uow   pg.UnitOfWork
	slips depositslip.Repository
	clear ClearChequeHandler
}

// NewClearDepositSlipHandler wires the handler around the cheque clearing it shares.
func NewClearDepositSlipHandler(uow pg.UnitOfWork, slips depositslip.Repository, clear ClearChequeHandler) ClearDepositSlipHandler {
	return ClearDepositSlipHandler{uow: uow, slips: slips, clear: clear}
}

// ErrExceptNotOnSlip is returned when an excepted cheque is not on the slip. Map to 422.
var ErrExceptNotOnSlip = errors.New("orders deposit slip: an excepted cheque is not on the slip")

// Handle clears the slip's cheques. [depositslip.ErrNotFound] and [ErrExceptNotOnSlip] are the caller's answers.
func (h ClearDepositSlipHandler) Handle(ctx context.Context, cmd ClearDepositSlipCommand) error {
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		on, err := h.clear.clock.dayOr(ctx, cmd.TenantID, cmd.On)
		if err != nil {
			return err
		}
		s, err := h.slips.GetByID(ctx, cmd.TenantID, cmd.SlipID)
		if err != nil {
			return err
		}
		if s.State() != depositslip.StateDeposited {
			return fmt.Errorf("%w: the slip has not been deposited", depositslip.ErrInvalid)
		}
		onSlip := make(map[string]bool, len(s.Lines()))
		for _, l := range s.Lines() {
			onSlip[l.ChequeID] = true
		}
		for _, id := range cmd.ExceptChequeIDs {
			if !onSlip[id] {
				return ErrExceptNotOnSlip
			}
		}
		if err := lockSlipMoney(ctx, h.clear.money.money, h.clear.money.cheques, cmd.TenantID, lineIDs(s.Lines())); err != nil {
			return err
		}
		if err := lockSlipCheques(ctx, h.clear.money.cheques, cmd.TenantID, s.Lines()); err != nil {
			return err
		}
		for _, l := range s.Lines() {
			if slices.Contains(cmd.ExceptChequeIDs, l.ChequeID) {
				continue
			}
			if err := h.clear.clearOne(ctx, cmd.TenantID, cheque.ID(l.ChequeID), on, cmd.By, true); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("orders clear_deposit_slip: %w", err)
	}
	return nil
}
