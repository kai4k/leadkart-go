package kind

import (
	"errors"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/permission"
)

// ErrUnknown means no document of that kind exists.
var ErrUnknown = errors.New("kind: unknown document kind")

// Entry is how one kind of document is read and printed.
type Entry struct {
	Slug  Slug
	Title string
	// ReadPermission is what a caller holds to print it.
	ReadPermission string
	// LeadScope narrows it to the caller's leads; the zero value means the whole company.
	LeadScope leadscope.Perms
	// LabelsConfigurable means the company sets its copy labels.
	LabelsConfigurable bool
	// TakesPeriod means it is printed for a from/to period.
	TakesPeriod bool
	// LayoutVersion is the shape of its print data, which the page that draws it reads.
	LayoutVersion int
}

// Complete reports whether the entry says everything a print needs.
func (e Entry) Complete() bool {
	return e.Slug != "" && e.Title != "" && e.ReadPermission != "" && e.LayoutVersion > 0
}

// Registry is the printable kinds.
type Registry map[Slug]Entry

// Entry answers the kind a path segment names (ErrUnknown).
func (r Registry) Entry(segment string) (Entry, error) {
	e, ok := r[Slug(segment)]
	if !ok {
		return Entry{}, ErrUnknown
	}
	return e, nil
}

// Registered is the kinds this build prints.
func Registered() Registry {
	purchase := permission.IdentityPermissions.Purchase
	orders := permission.IdentityPermissions.Orders
	leads := leadscope.Perms{ReadAll: orders.Orders.ReadAll, ReadTeam: orders.Orders.ReadTeam}
	entries := []Entry{
		{Slug: Invoice, Title: "Tax invoice", ReadPermission: orders.Invoices.Read, LeadScope: leads, LabelsConfigurable: true},
		{Slug: CreditNote, Title: "Credit note", ReadPermission: orders.Invoices.Read, LeadScope: leads, LabelsConfigurable: true},
		{Slug: Receipt, Title: "Receipt", ReadPermission: orders.Payments.Read, LeadScope: leads},
		{
			Slug: PackingSlip, Title: "Packing slip", ReadPermission: permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read,
			LeadScope: leads, LabelsConfigurable: true,
		},
		{Slug: CustomerStatement, Title: "Statement of account", ReadPermission: orders.Payments.Read, LeadScope: leads, TakesPeriod: true},
		{Slug: PurchaseOrder, Title: "Purchase order", ReadPermission: purchase.Orders.Read},
		{Slug: DebitNote, Title: "Debit note", ReadPermission: purchase.Bills.Read, LabelsConfigurable: true},
		{Slug: JobWorkChallan, Title: "Delivery challan for job work", ReadPermission: purchase.JobWork.Read, LabelsConfigurable: true},
		{Slug: DepositSlip, Title: "Bank deposit slip", ReadPermission: permission.IdentityPermissions.Orders.Cheques.Reconcile},
	}
	registry := make(Registry, len(entries))
	for _, e := range entries {
		e.LayoutVersion = 1
		registry[e.Slug] = e
	}
	return registry
}
