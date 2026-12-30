package adapters

import (
	"encoding/json"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// shortfallDoc is one product the reservation was short of, as the stock_shortfalls column holds it.
type shortfallDoc struct {
	ProductID         string `json:"product_id"`
	RequestedQuantity int64  `json:"requested_quantity"`
	AvailableQuantity int64  `json:"available_quantity"`
}

// stockGapDoc is the batch Inventory could not reserve from, as the stock_gap column holds it.
type stockGapDoc struct {
	BatchID     string `json:"batch_id"`
	BatchNumber string `json:"batch_number"`
	Field       string `json:"field"`
}

// stockDocs are the order's shortfalls and gap as their columns: the shortfalls are never null, the gap is NULL when
// there is none.
func stockDocs(o *order.Order) (shortfalls, gap []byte, err error) {
	docs := make([]shortfallDoc, 0, len(o.StockShortfalls()))
	for _, s := range o.StockShortfalls() {
		docs = append(docs, shortfallDoc(s))
	}
	if shortfalls, err = json.Marshal(docs); err != nil {
		return nil, nil, fmt.Errorf("orders repo: marshal stock shortfalls: %w", err)
	}
	if g := o.StockGap(); g != nil {
		if gap, err = json.Marshal(stockGapDoc(*g)); err != nil {
			return nil, nil, fmt.Errorf("orders repo: marshal stock gap: %w", err)
		}
	}
	return shortfalls, gap, nil
}

// stockFromDocs reads the two columns back.
func stockFromDocs(shortfalls, gap []byte) ([]order.Shortfall, *order.StockGap, error) {
	var docs []shortfallDoc
	if len(shortfalls) > 0 {
		if err := json.Unmarshal(shortfalls, &docs); err != nil {
			return nil, nil, fmt.Errorf("orders repo: unmarshal stock shortfalls: %w", err)
		}
	}
	var out []order.Shortfall
	for _, d := range docs {
		out = append(out, order.Shortfall(d))
	}
	if len(gap) == 0 {
		return out, nil, nil
	}
	var g stockGapDoc
	if err := json.Unmarshal(gap, &g); err != nil {
		return nil, nil, fmt.Errorf("orders repo: unmarshal stock gap: %w", err)
	}
	found := order.StockGap(g)
	return out, &found, nil
}
