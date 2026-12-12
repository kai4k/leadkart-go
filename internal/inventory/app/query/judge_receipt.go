package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
)

// MaxJudgedLines bounds one judgement (a goods receipt's lines).
const MaxJudgedLines = 500

// ReceiptFactsReader reads what receipt lines are judged against: for each line, the product's standing
// and the batch its number names. The answer is aligned with the lines asked.
type ReceiptFactsReader interface {
	ReceiptFacts(ctx context.Context, tenantID tenant.ID, lines []receiving.ReceiptLine) ([]receiving.LineFacts, error)
}

// JudgeReceiptQuery names the lines of a goods receipt about to be posted.
type JudgeReceiptQuery struct {
	TenantID tenant.ID
	Lines    []receiving.ReceiptLine
}

// LineVerdict is the judgement of one line: Code is the refusal's wire code (empty when accepted), Field and
// FieldCode the printed field a maker refusal names, Warnings the non-fatal conditions.
type LineVerdict struct {
	LineNo    int
	Warnings  []string
	Code      string
	Field     string
	FieldCode string
}

// JudgeReceiptHandler answers, before a goods receipt is posted, which of its lines Inventory would refuse. It
// runs the rule the receipt step runs ([receiving.JudgeLines]), so a line is refused for the same reason by
// both; the saga then refuses only what changed in between. It reads and writes nothing else.
type JudgeReceiptHandler struct {
	facts  ReceiptFactsReader
	policy PolicyReader
	now    func() time.Time
}

// NewJudgeReceiptHandler wires the handler. Every argument is required.
func NewJudgeReceiptHandler(facts ReceiptFactsReader, policy PolicyReader, now func() time.Time) JudgeReceiptHandler {
	if facts == nil || policy == nil || now == nil {
		panic("query: NewJudgeReceiptHandler facts, policy and clock required")
	}
	return JudgeReceiptHandler{facts: facts, policy: policy, now: now}
}

// Handle judges every line, in line order. A refusal the rule does not name is returned, never answered.
func (h JudgeReceiptHandler) Handle(ctx context.Context, q JudgeReceiptQuery) ([]LineVerdict, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("judge receipt: tenant id required")
	}
	if len(q.Lines) == 0 || len(q.Lines) > MaxJudgedLines {
		return nil, fmt.Errorf("judge receipt: between 1 and %d lines", MaxJudgedLines)
	}
	facts, err := h.facts.ReceiptFacts(ctx, q.TenantID, q.Lines)
	if err != nil {
		return nil, fmt.Errorf("judge receipt: %w", err)
	}
	if len(facts) != len(q.Lines) {
		return nil, fmt.Errorf("judge receipt: %d facts for %d lines", len(facts), len(q.Lines))
	}
	pol, err := h.policy.ReadPolicy(ctx, q.TenantID)
	if err != nil {
		return nil, fmt.Errorf("judge receipt: read the company policy: %w", err)
	}
	out := make([]LineVerdict, 0, len(q.Lines))
	for _, v := range receiving.JudgeLines(facts, q.Lines, batch.SaleWindowFrom(pol.Policy, h.now())) {
		if v.Err != nil && v.Code == "" {
			return nil, fmt.Errorf("judge receipt: line %d: %w", v.LineNo, v.Err)
		}
		out = append(out, LineVerdict{LineNo: v.LineNo, Warnings: v.Warnings, Code: string(v.Code), Field: v.Field, FieldCode: v.FieldCode})
	}
	return out, nil
}
