package ports

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

// SummaryDto is the wire shape of GET /home/summary. Every widget is a pointer with
// omitzero: a widget the caller may not see (or another Home's) is absent.
type SummaryDto struct {
	Kind        string     `json:"kind"`
	AsOf        string     `json:"as_of"` // RFC 3339 with the company's offset
	CompanyName string     `json:"company_name"`
	Scope       string     `json:"scope"`
	Widgets     WidgetsDto `json:"widgets"`
}

// WidgetsDto holds the widgets implemented so far.
type WidgetsDto struct {
	OrdersMonth     *OrdersMonthDto     `json:"orders_month,omitzero"`
	MyOrders        *MyOrdersDto        `json:"my_orders,omitzero"`
	InvoicesToRaise *InvoicesToRaiseDto `json:"invoices_to_raise,omitzero"`
}

// OrdersMonthDto is the orders_month widget.
type OrdersMonthDto struct {
	Period                   string          `json:"period"`
	Total                    int64           `json:"total"`
	ByState                  []StateCountDto `json:"by_state"`
	Open                     int64           `json:"open"`
	WaitingOver24hForInvoice int64           `json:"waiting_over_24h_for_invoice"`
}

// StateCountDto is one state of orders_month.
type StateCountDto struct {
	State string `json:"state"`
	Count int64  `json:"count"`
}

// MyOrdersDto is the my_orders widget.
type MyOrdersDto struct {
	Items []MyOrderDto `json:"items"`
}

// MyOrderDto is one order of my_orders.
type MyOrderDto struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	TotalPaise int64  `json:"total_paise"`
	State      string `json:"state"`
}

// InvoicesToRaiseDto is the invoices_to_raise widget.
type InvoicesToRaiseDto struct {
	Count int64               `json:"count"`
	Items []InvoiceToRaiseDto `json:"items"`
}

// InvoiceToRaiseDto is one packed order waiting for its invoice.
type InvoiceToRaiseDto struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Place       string  `json:"place"`
	Items       int64   `json:"items"`
	Flag        *string `json:"flag"`
	AmountPaise int64   `json:"amount_paise"`
}

func toDTO(s query.Summary) SummaryDto {
	out := SummaryDto{
		Kind: string(s.Kind), AsOf: s.AsOf.Format(time.RFC3339), CompanyName: s.CompanyName, Scope: s.Scope,
	}
	if m := s.Widgets.OrdersMonth; m != nil {
		by := make([]StateCountDto, 0, len(m.ByState))
		for _, c := range m.ByState {
			by = append(by, StateCountDto{State: c.State, Count: c.Count})
		}
		out.Widgets.OrdersMonth = &OrdersMonthDto{
			Period: m.Period, Total: m.Total, ByState: by, Open: m.Open, WaitingOver24hForInvoice: m.WaitingOver24hForInvoice,
		}
	}
	if m := s.Widgets.MyOrders; m != nil {
		items := make([]MyOrderDto, 0, len(m.Items))
		for _, o := range m.Items {
			items = append(items, MyOrderDto{ID: o.ID, Name: o.Name, TotalPaise: o.TotalPaise, State: o.State})
		}
		out.Widgets.MyOrders = &MyOrdersDto{Items: items}
	}
	if w := s.Widgets.InvoicesToRaise; w != nil {
		items := make([]InvoiceToRaiseDto, 0, len(w.Items))
		for _, i := range w.Items {
			d := InvoiceToRaiseDto{ID: i.ID, Name: i.Name, Place: i.Place, Items: i.Items, AmountPaise: i.AmountPaise}
			if i.Flag != "" {
				flag := i.Flag
				d.Flag = &flag
			}
			items = append(items, d)
		}
		out.Widgets.InvoicesToRaise = &InvoicesToRaiseDto{Count: w.Count, Items: items}
	}
	return out
}
