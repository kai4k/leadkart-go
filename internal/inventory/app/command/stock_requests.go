package command

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// The three requests other modules send Inventory as a saga (design X4E §2 to §4) share one shape: open ONE
// tenant transaction; a request already in the decision ledger is answered again with the reply it got and
// nothing changes; else judge the whole request WITHOUT writing, write it only when every part is accepted,
// then record the decision and enqueue the reply in the same transaction. A domain refusal is an answer,
// never an error (it would dead-letter); only a fault is returned, which rolls the transaction back and
// retries the delivery. Stock is the pivot of every saga and is never compensated.

// decision is a participant's judgement of one request: the reply, and the reason when it refused.
type decision struct {
	reason stockrequest.Reason
	answer integrationevents.Event
}

// requestHost runs the shape the three handlers share.
type requestHost struct {
	uow      pg.TenantUnitOfWork
	requests stockrequest.Repository
	outbox   OutboxEnqueuer
	now      func() time.Time
}

func newRequestHost(uow pg.TenantUnitOfWork, requests stockrequest.Repository, outbox OutboxEnqueuer, now func() time.Time) requestHost {
	if uow == nil || requests == nil || outbox == nil || now == nil {
		panic("command: a stock request handler needs its unit of work, ledger, outbox and clock")
	}
	return requestHost{uow: uow, requests: requests, outbox: outbox, now: now}
}

// requestOf names a request: who sent it for which company, what it asks and what it is about.
type requestOf struct {
	tenantID tenancy.ID
	id       uuid.UUID
	kind     stockrequest.Kind
	sourceID string
	actor    memberid.ID
}

// run decides the request once. decide runs inside the transaction, after the ledger lookup.
func (h requestHost) run(ctx context.Context, req requestOf, decide func(ctx context.Context) (decision, error)) error {
	if req.tenantID.IsZero() {
		return fmt.Errorf("%w: tenant id required", batch.ErrInvalid)
	}
	if req.id == uuid.Nil {
		// Every nil id would share one ledger row: the second request would be answered with the first's reply.
		return fmt.Errorf("%w: request id required", batch.ErrInvalid)
	}
	if req.actor == "" {
		return fmt.Errorf("%w: actor required", batch.ErrInvalid)
	}
	return h.uow.WithinTenantTx(ctx, tenancy.ID(req.tenantID), func(ctx context.Context) error {
		id := stockrequest.ID(req.id.String())
		prior, err := h.requests.GetByID(ctx, req.tenantID, id)
		switch {
		case err == nil:
			again, derr := answerOf(prior)
			if derr != nil {
				return derr
			}
			return h.outbox.EnqueueInTx(ctx, again)
		case !errors.Is(err, stockrequest.ErrNotFound):
			return fmt.Errorf("stock request: read the ledger: %w", err)
		}
		d, err := decide(ctx)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(d.answer)
		if err != nil {
			return fmt.Errorf("stock request: encode the answer: %w", err)
		}
		var row *stockrequest.Request
		if d.reason == "" {
			row, err = stockrequest.NewDone(id, req.tenantID, req.kind, req.sourceID, raw, req.actor, h.now())
		} else {
			row, err = stockrequest.NewRefused(id, req.tenantID, req.kind, req.sourceID, d.reason, raw, req.actor, h.now())
		}
		if err != nil {
			return fmt.Errorf("stock request: %w", err)
		}
		// Two deliveries deciding at once: the second Add conflicts, the delivery retries and finds the row.
		if err := h.requests.Add(ctx, row); err != nil {
			return fmt.Errorf("stock request: record the decision: %w", err)
		}
		return h.outbox.EnqueueInTx(ctx, d.answer)
	})
}

// answerKey is the reply a decided request got: its kind and how it ended.
type answerKey struct {
	kind    stockrequest.Kind
	outcome stockrequest.Outcome
}

// answerTypes is the reply event of every (kind, outcome).
var answerTypes = map[answerKey]func([]byte) (integrationevents.Event, error){
	{stockrequest.KindOrderShipment, stockrequest.OutcomeDone}:             decodeAnswer[integrationevents.OrderStockShippedV1],
	{stockrequest.KindOrderShipment, stockrequest.OutcomeRefused}:          decodeAnswer[integrationevents.OrderStockShipRefusedV1],
	{stockrequest.KindPurchaseReceipt, stockrequest.OutcomeDone}:           decodeAnswer[integrationevents.PurchasedStockReceivedV1],
	{stockrequest.KindPurchaseReceipt, stockrequest.OutcomeRefused}:        decodeAnswer[integrationevents.PurchasedStockRefusedV1],
	{stockrequest.KindMakerReturn, stockrequest.OutcomeDone}:               decodeAnswer[integrationevents.StockReturnedToMakerV1],
	{stockrequest.KindMakerReturn, stockrequest.OutcomeRefused}:            decodeAnswer[integrationevents.StockReturnRefusedV1],
	{stockrequest.KindOrderRelease, stockrequest.OutcomeDone}:              decodeAnswer[integrationevents.OrderStockReleasedV1],
	{stockrequest.KindOrderReservation, stockrequest.OutcomeDone}:          decodeAnswer[integrationevents.OrderStockReservedV1],
	{stockrequest.KindOrderReservation, stockrequest.OutcomeRefused}:       decodeAnswer[integrationevents.StockReservationFailedV1],
	{stockrequest.KindCustomerReturnReversal, stockrequest.OutcomeDone}:    decodeAnswer[integrationevents.CustomerReturnReversedV1],
	{stockrequest.KindCustomerReturnReversal, stockrequest.OutcomeRefused}: decodeAnswer[integrationevents.CustomerReturnReversalRefusedV1],
	{stockrequest.KindPurchaseReversal, stockrequest.OutcomeDone}:          decodeAnswer[integrationevents.PurchasedStockReversedV1],
	{stockrequest.KindPurchaseReversal, stockrequest.OutcomeRefused}:       decodeAnswer[integrationevents.PurchaseReversalRefusedV1],
}

func decodeAnswer[E integrationevents.Event](raw []byte) (integrationevents.Event, error) {
	var e E
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, err
	}
	return e, nil
}

// answerOf is the reply a decided request got, as the event it was.
func answerOf(r *stockrequest.Request) (integrationevents.Event, error) {
	decode, ok := answerTypes[answerKey{r.Kind(), r.Outcome()}]
	if !ok {
		return nil, fmt.Errorf("stock request %s: no reply is known for %s/%s", r.ID(), r.Kind(), r.Outcome())
	}
	ev, err := decode(r.Answer())
	if err != nil {
		return nil, fmt.Errorf("stock request %s: decode the recorded answer: %w", r.ID(), err)
	}
	return ev, nil
}

// uuidOf is a typed id as a uuid, for the events.
func uuidOf(id string) uuid.UUID {
	u, err := uuid.Parse(id)
	if err != nil {
		return uuid.Nil
	}
	return u
}

// stamp is the claims every reply carries.
func (h requestHost) stamp(tenantID tenancy.ID) (uuid.UUID, time.Time) {
	return uuidOf(tenantID.String()), h.now().UTC()
}

// ----- ShipOrderForDispatch ----------------------------------------------------

// ShipOrderForDispatchCommand is Orders' request to ship an order's hold for a dispatch attempt
// (orders.order_dispatch_started.v1). Expected is what the order confirmed, per product.
type ShipOrderForDispatchCommand struct {
	TenantID tenancy.ID
	// RequestID is the dispatch attempt id.
	RequestID         uuid.UUID
	OrderID           uuid.UUID
	ConsignmentNoteID uuid.UUID
	Actor             memberid.ID
	Expected          []ProductQuantity
}

// ShipOrderForDispatchHandler ships an order's hold for a dispatch attempt and answers Orders by event:
// [integrationevents.OrderStockShippedV1], or [integrationevents.OrderStockShipRefusedV1] with
// order_stock_not_held, order_stock_mismatch or order_stock_expired (nothing moved). These three are the closed
// list Orders accepts (orders dispatchrequest.Reason); a test pins the strings.
//
// Two domain conditions are not answered: a held batch with no batch number or no printed expiry (an imported
// batch) cannot be shipped, the number being printed on the invoice and the expiry judged by the expiry rule,
// so it is returned as a fault (a completeness.MissingError) and the delivery retries, then dead-letters for
// an operator. Neither is reachable through a reservation (FEFO never holds such a batch), so the closed list
// of three refusals stays as it is.
//
// Idempotent by dedup-ledger: the request id is the dispatch attempt id, kept in
// inventory.stock_requests in the same transaction as the shipment and its reply.
type ShipOrderForDispatchHandler struct {
	host requestHost
	step shipStep
}

// NewShipOrderForDispatchHandler wires the handler. Every argument is required.
func NewShipOrderForDispatchHandler(uow pg.TenantUnitOfWork, requests stockrequest.Repository, batches batch.Repository, movements stockmovement.Repository, ledger ReservationLedger, policy PolicyReader, outbox OutboxEnqueuer, now func() time.Time, newMovementID func() stockmovement.ID) ShipOrderForDispatchHandler {
	if newMovementID == nil {
		panic("command: NewShipOrderForDispatchHandler newMovementID required")
	}
	return ShipOrderForDispatchHandler{host: newRequestHost(uow, requests, outbox, now),
		step: shipStep{batches: batches, movements: movements, ledger: ledger, policy: policy, now: now, newMovementID: newMovementID}}
}

// Handle decides the request. A refusal is answered, never returned.
func (h ShipOrderForDispatchHandler) Handle(ctx context.Context, cmd ShipOrderForDispatchCommand) error {
	req := requestOf{tenantID: cmd.TenantID, id: cmd.RequestID, kind: stockrequest.KindOrderShipment, sourceID: cmd.OrderID.String(), actor: cmd.Actor}
	return h.host.run(ctx, req, func(ctx context.Context) (decision, error) {
		tid, at := h.host.stamp(cmd.TenantID)
		plan, err := h.step.plan(ctx, cmd.TenantID, cmd.OrderID.String(), cmd.Expected)
		if err != nil {
			reason, ok := shipRefusal(err)
			if !ok {
				return decision{}, err
			}
			refused := integrationevents.OrderStockShipRefusedV1{OrderID: cmd.OrderID, AttemptID: cmd.RequestID, Reason: string(reason), TenantIDClaim: tid, OccurredAtUTC: at}
			if fault, isFault := errors.AsType[*holdFault](err); isFault {
				refused.ProductID, refused.BatchID = uuidOf(fault.productID), uuidOf(fault.batchID)
			}
			return decision{reason: reason, answer: refused}, nil
		}
		if err := h.step.ship(ctx, cmd.TenantID, cmd.OrderID.String(), cmd.Actor, plan); err != nil {
			return decision{}, err
		}
		return decision{answer: integrationevents.OrderStockShippedV1{OrderID: cmd.OrderID, AttemptID: cmd.RequestID, BatchCount: len(plan.holds),
			ShippedByMembership: uuidOf(cmd.Actor.String()), TenantIDClaim: tid, OccurredAtUTC: at}}, nil
	})
}

// shipRefusal names a refusal of the shipment by its wire code.
func shipRefusal(err error) (stockrequest.Reason, bool) {
	switch {
	case errors.Is(err, ErrOrderStockNotHeld):
		return stockrequest.ReasonOrderStockNotHeld, true
	case errors.Is(err, ErrOrderStockMismatch):
		return stockrequest.ReasonOrderStockMismatch, true
	case errors.Is(err, batch.ErrExpired), errors.Is(err, batch.ErrBlocked):
		return stockrequest.ReasonOrderStockExpired, true
	}
	return "", false
}

// ----- ReceiveGoodsReceipt -------------------------------------------------------

// ReceiptStockLine is one product line of a recorded goods receipt (purchase.goods_receipt_recorded.v1).
type ReceiptStockLine struct {
	LineNo                     int
	ProductID                  product.ID
	BatchNumber                string
	ManufactureDate            time.Time
	ExpiryDate                 time.Time
	ManufacturerName           string
	ManufacturingLicenceNumber string
	MRPPaise                   int64
	LandedRatePaise            int64
	Quantity                   int64
}

// ReceiveGoodsReceiptCommand is Purchase's request to take a receipt's product lines in.
type ReceiveGoodsReceiptCommand struct {
	TenantID tenancy.ID
	// RequestID is the goods receipt id.
	RequestID uuid.UUID
	// Reference is the receipt number (GRN-0001): the ledger rows keep it.
	Reference string
	Actor     memberid.ID
	Lines     []ReceiptStockLine
}

// ReceiveGoodsReceiptHandler takes every line of a goods receipt in, all or nothing, and answers Purchase by
// event: [integrationevents.PurchasedStockReceivedV1], or [integrationevents.PurchasedStockRefusedV1] with
// the first refused line (nothing moved). A batch another path made at the same moment
// ([batch.ErrBatchNumberTaken]) is returned: the retry finds it.
//
// Idempotent by dedup-ledger: the request id is the receipt id, kept in
// inventory.stock_requests in the same transaction as the stock and its reply.
type ReceiveGoodsReceiptHandler struct {
	host requestHost
	step receiveStep
}

// NewReceiveGoodsReceiptHandler wires the handler. Every argument is required.
func NewReceiveGoodsReceiptHandler(uow pg.TenantUnitOfWork, requests stockrequest.Repository, products product.Repository, batches batch.Repository, movements stockmovement.Repository, policy PolicyReader, outbox OutboxEnqueuer, now func() time.Time, newBatchID func() batch.ID, newMovementID func() stockmovement.ID) ReceiveGoodsReceiptHandler {
	if newBatchID == nil || newMovementID == nil {
		panic("command: NewReceiveGoodsReceiptHandler ID factories required")
	}
	return ReceiveGoodsReceiptHandler{host: newRequestHost(uow, requests, outbox, now),
		step: receiveStep{products: products, batches: batches, movements: movements, policy: policy, now: now,
			inbound: inboundStep{newBatchID: newBatchID, newMovementID: newMovementID}}}
}

// judgedLine is a receipt line accepted by [receiving.JudgeLine], ready to write.
type judgedLine struct {
	lineNo int
	cmd    receiveLine
	p      *product.Product
	w      batch.SaleWindow
	// sawBatch is whether the judge found the line's batch: one that exists, or one an earlier line of
	// the receipt makes.
	sawBatch bool
}

// Handle decides the request. A refusal is answered, never returned.
func (h ReceiveGoodsReceiptHandler) Handle(ctx context.Context, cmd ReceiveGoodsReceiptCommand) error {
	req := requestOf{tenantID: cmd.TenantID, id: cmd.RequestID, kind: stockrequest.KindPurchaseReceipt, sourceID: cmd.RequestID.String(), actor: cmd.Actor}
	return h.host.run(ctx, req, func(ctx context.Context) (decision, error) {
		if len(cmd.Lines) == 0 {
			return decision{}, fmt.Errorf("%w: a goods receipt request names no product line", batch.ErrInvalid)
		}
		tid, at := h.host.stamp(cmd.TenantID)
		judged, warnings, err := h.judge(ctx, cmd)
		if err != nil {
			line, reason, field, fieldCode, ok := refusedLine(err)
			if !ok {
				return decision{}, err
			}
			return decision{reason: reason, answer: integrationevents.PurchasedStockRefusedV1{ReceiptID: cmd.RequestID, Reason: string(reason),
				LineNo: line, Field: field, FieldCode: fieldCode, TenantIDClaim: tid, OccurredAtUTC: at}}, nil
		}
		received, err := h.write(ctx, judged)
		if err != nil {
			return decision{}, err
		}
		return decision{answer: integrationevents.PurchasedStockReceivedV1{ReceiptID: cmd.RequestID, Lines: received, Warnings: warnings,
			TenantIDClaim: tid, OccurredAtUTC: at}}, nil
	})
}

// judge reads every line and judges them all ([receiving.JudgeLines]), in line order, writing nothing. The
// first refused line (a [*lineRefusal]) is the answer; a verdict this rule does not name is a fault.
func (h ReceiveGoodsReceiptHandler) judge(ctx context.Context, cmd ReceiveGoodsReceiptCommand) ([]judgedLine, []string, error) {
	w, err := h.step.window(ctx, cmd.TenantID)
	if err != nil {
		return nil, nil, err
	}
	var (
		lines = make([]receiving.ReceiptLine, 0, len(cmd.Lines))
		facts = make([]receiving.LineFacts, 0, len(cmd.Lines))
		out   = make([]judgedLine, 0, len(cmd.Lines))
		made  = map[string]bool{} // the batch numbers an earlier line of this receipt makes
	)
	for _, l := range cmd.Lines {
		line := receiveLine{TenantID: cmd.TenantID, ProductID: l.ProductID, ActorMembershipID: cmd.Actor,
			BatchNumber: l.BatchNumber, ManufactureDate: l.ManufactureDate, ExpiryDate: l.ExpiryDate, ManufacturerName: l.ManufacturerName,
			ManufacturingLicenceNumber: l.ManufacturingLicenceNumber, MRPPaise: l.MRPPaise, LandedRatePaise: l.LandedRatePaise,
			Quantity: l.Quantity, SourceReference: cmd.Reference}
		p, f, err := h.step.lookup(ctx, line)
		if err != nil {
			return nil, nil, err
		}
		rl := lineOf(line)
		rl.LineNo = l.LineNo
		lines, facts = append(lines, rl), append(facts, f)
		key := string(l.ProductID) + "\x00" + l.BatchNumber
		out = append(out, judgedLine{lineNo: l.LineNo, cmd: line, p: p, w: w, sawBatch: f.Batch != nil || made[key]})
		made[key] = true
	}
	warnings := []string{}
	for _, v := range receiving.JudgeLines(facts, lines, w) {
		if v.Err != nil {
			return nil, nil, &lineRefusal{verdict: v}
		}
		for _, warning := range v.Warnings {
			if !slices.Contains(warnings, warning) {
				warnings = append(warnings, warning)
			}
		}
	}
	return out, warnings, nil
}

// lineRefusal is the first refused line of a receipt.
type lineRefusal struct{ verdict receiving.Verdict }

func (e *lineRefusal) Error() string {
	return fmt.Sprintf("line %d: %v", e.verdict.LineNo, e.verdict.Err)
}
func (e *lineRefusal) Unwrap() error { return e.verdict.Err }

// refusedLine reads a [lineRefusal] the receipt rule names (it has a code).
func refusedLine(err error) (lineNo int, reason stockrequest.Reason, field, fieldCode string, ok bool) {
	lr, isLine := errors.AsType[*lineRefusal](err)
	if !isLine || lr.verdict.Code == "" {
		return 0, "", "", "", false
	}
	return lr.verdict.LineNo, lr.verdict.Code, lr.verdict.Field, lr.verdict.FieldCode, true
}

// write takes the judged lines in, in (product, batch number) order: the order two receipts lock the same
// batches in, so they queue instead of deadlocking. It answers the batch of each line, in line order.
func (h ReceiveGoodsReceiptHandler) write(ctx context.Context, judged []judgedLine) ([]integrationevents.ReceivedLine, error) {
	order := slices.Clone(judged)
	slices.SortStableFunc(order, func(a, b judgedLine) int {
		return cmp.Or(cmp.Compare(a.cmd.ProductID, b.cmd.ProductID), strings.Compare(a.cmd.BatchNumber, b.cmd.BatchNumber))
	})
	byLine := make(map[int]integrationevents.ReceivedLine, len(order))
	for _, j := range order {
		res, err := h.step.apply(ctx, j.p, j.cmd, j.w, j.sawBatch)
		if err != nil {
			return nil, err
		}
		byLine[j.lineNo] = integrationevents.ReceivedLine{LineNo: j.lineNo, BatchID: uuidOf(res.BatchID.String()), Created: res.Created}
	}
	out := make([]integrationevents.ReceivedLine, 0, len(judged))
	for _, j := range judged {
		out = append(out, byLine[j.lineNo])
	}
	return out, nil
}

// ----- ReturnDebitNoteGoods ------------------------------------------------------

// BatchQuantity is a quantity of one batch.
type BatchQuantity struct {
	BatchID  batch.ID
	Quantity int64
	// CostPaise is what a cancelled receipt's units came in at in total; no other request carries it.
	CostPaise int64
}

// ReturnDebitNoteGoodsCommand is Purchase's request to send a debit note's quarantined units back to the maker.
type ReturnDebitNoteGoodsCommand struct {
	TenantID tenancy.ID
	// RequestID is the debit note id.
	RequestID uuid.UUID
	// Reference is the debit note number (DN-0001): the ledger rows keep it.
	Reference string
	Actor     memberid.ID
	Returns   []BatchQuantity
}

// ReturnDebitNoteGoodsHandler returns a debit note's batches to the maker, all or nothing, and answers Purchase
// by event: [integrationevents.StockReturnedToMakerV1], or [integrationevents.StockReturnRefusedV1] with
// batch_not_found or not_quarantined (nothing moved).
//
// Idempotent by dedup-ledger: the request id is the debit note id, kept in
// inventory.stock_requests in the same transaction as the return and its reply.
type ReturnDebitNoteGoodsHandler struct {
	host requestHost
	step returnStep
}

// NewReturnDebitNoteGoodsHandler wires the handler. Every argument is required.
func NewReturnDebitNoteGoodsHandler(uow pg.TenantUnitOfWork, requests stockrequest.Repository, batches batch.Repository, movements stockmovement.Repository, policy PolicyReader, outbox OutboxEnqueuer, now func() time.Time, newMovementID func() stockmovement.ID) ReturnDebitNoteGoodsHandler {
	if newMovementID == nil {
		panic("command: NewReturnDebitNoteGoodsHandler newMovementID required")
	}
	return ReturnDebitNoteGoodsHandler{host: newRequestHost(uow, requests, outbox, now),
		step: returnStep{batches: batches, movements: movements, policy: policy, now: now, newMovementID: newMovementID}}
}

// Handle decides the request. A refusal is answered, never returned.
func (h ReturnDebitNoteGoodsHandler) Handle(ctx context.Context, cmd ReturnDebitNoteGoodsCommand) error {
	req := requestOf{tenantID: cmd.TenantID, id: cmd.RequestID, kind: stockrequest.KindMakerReturn, sourceID: cmd.RequestID.String(), actor: cmd.Actor}
	return h.host.run(ctx, req, func(ctx context.Context) (decision, error) {
		tid, at := h.host.stamp(cmd.TenantID)
		returns, err := perBatch(cmd.Returns)
		if err != nil {
			return decision{}, err
		}
		// Lock the batches in id order and judge them all before the first one moves.
		for _, r := range returns {
			reason, err := h.judge(ctx, cmd.TenantID, r)
			if err != nil {
				return decision{}, err
			}
			if reason != "" {
				return decision{reason: reason, answer: integrationevents.StockReturnRefusedV1{NoteID: cmd.RequestID, Reason: string(reason),
					BatchID: uuidOf(r.BatchID.String()), TenantIDClaim: tid, OccurredAtUTC: at}}, nil
			}
		}
		for _, r := range returns {
			if err := h.step.returnBatch(ctx, returnLine{TenantID: cmd.TenantID, BatchID: r.BatchID,
				ActorMembershipID: cmd.Actor, Quantity: r.Quantity, SourceReference: cmd.Reference}); err != nil {
				return decision{}, err
			}
		}
		return decision{answer: integrationevents.StockReturnedToMakerV1{NoteID: cmd.RequestID, TenantIDClaim: tid, OccurredAtUTC: at}}, nil
	})
}

// judge locks one batch (a no-write update takes the row lock until the transaction ends) and answers the
// reason it cannot give the units back, or "".
func (h ReturnDebitNoteGoodsHandler) judge(ctx context.Context, tenantID tenancy.ID, r BatchQuantity) (stockrequest.Reason, error) {
	var quarantined int64
	err := h.step.batches.UpdateByID(ctx, tenantID, r.BatchID, func(b *batch.Batch) (bool, error) {
		quarantined = b.QuantityQuarantined()
		return false, nil
	})
	switch {
	case errors.Is(err, batch.ErrNotFound):
		return stockrequest.ReasonBatchNotFound, nil
	case err != nil:
		return "", fmt.Errorf("return debit note goods: lock batch %s: %w", r.BatchID, err)
	case quarantined < r.Quantity:
		return stockrequest.ReasonNotQuarantined, nil
	}
	return "", nil
}

// perBatch sums the returns per batch and orders them by batch id: the order two notes lock the same
// batches in. A quantity that is not positive, or no return at all, is no request this module can answer.
func perBatch(returns []BatchQuantity) ([]BatchQuantity, error) {
	if len(returns) == 0 {
		return nil, fmt.Errorf("%w: a debit note request names no batch", batch.ErrInvalid)
	}
	sum := map[batch.ID]BatchQuantity{}
	for _, r := range returns {
		if r.Quantity <= 0 {
			return nil, fmt.Errorf("%w: quantity must be > 0 (got %d)", batch.ErrInvalid, r.Quantity)
		}
		s := sum[r.BatchID]
		sum[r.BatchID] = BatchQuantity{BatchID: r.BatchID, Quantity: s.Quantity + r.Quantity, CostPaise: s.CostPaise + r.CostPaise}
	}
	out := make([]BatchQuantity, 0, len(sum))
	for _, s := range sum {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b BatchQuantity) int { return cmp.Compare(a.BatchID, b.BatchID) })
	return out, nil
}
