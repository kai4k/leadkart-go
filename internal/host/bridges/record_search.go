// record_search.go — the modules' own list searches as global record search's groups. Each function
// converts one list handler: the list's filters, ordering and lead scope apply unchanged.
package bridges

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/money"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	searchquery "github.com/leadkart/leadkart-go/internal/search/app/query"
)

// minCustomerTextChars is the shortest customer name the orders lists search by.
const minCustomerTextChars = 3

// LeadSearchGroup searches the CRM's lead list.
func LeadSearchGroup(list crmquery.ListLeadsHandler, team crmcommand.TeamReader) searchquery.Group {
	p := permission.IdentityPermissions.Crm.Leads
	return searchquery.Group{
		Kind: "leads", Shapes: searchquery.ShapePhone | searchquery.ShapeGSTIN | searchquery.ShapeText,
		Permissions: []string{p.Read},
		Search: func(ctx context.Context, tenantID tenancy.ID, shape searchquery.Shape, q string, limit int) ([]searchquery.Hit, error) {
			scope, err := authn.ResolveLeadScope(ctx, team, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam, ReadUnassigned: p.ReadUnassigned})
			if err != nil {
				return nil, fmt.Errorf("lead scope: %w", err)
			}
			var f crmlead.ListFilter
			switch {
			case shape.Has(searchquery.ShapePhone):
				phone, err := listquery.ParsePhone(q)
				if err != nil {
					return nil, fmt.Errorf("lead phone: %w", err)
				}
				if phone.Exact {
					f.PhoneExact = phone.Digits
				} else {
					f.PhonePrefix = phone.Digits
				}
			case shape.Has(searchquery.ShapeGSTIN):
				f.GSTIN = strings.ToUpper(q)
			default:
				f.NameQuery = q
			}
			page, err := list.Handle(ctx, crmquery.ListLeadsQuery{
				TenantID: tenantID, PageSize: limit, Scope: scope, Filter: f,
				Sort: listquery.Sort{Key: "created", Dir: listquery.Desc},
			})
			if err != nil {
				return nil, fmt.Errorf("leads: %w", err)
			}
			return hitsOf(page.Items, func(l crmquery.LeadView) searchquery.Hit {
				return searchquery.Hit{ID: l.ID, Title: l.ContactName, Subtitle: l.City}
			}), nil
		},
	}
}

// OrdersSearch is the Orders lists global record search reads.
type OrdersSearch struct {
	Customers  ordersquery.ListCustomerAccountsHandler
	Orders     ordersquery.ListOrdersPageHandler
	Quotations ordersquery.ListQuotationsPageHandler
	Invoices   ordersquery.ListInvoicesPageHandler
	Cheques    ordersquery.ListChequesPageHandler
	Team       ordersquery.TeamReader
}

func (s OrdersSearch) orderScope(ctx context.Context) (leadscope.Scope, error) {
	p := permission.IdentityPermissions.Orders.Orders
	scope, err := authn.ResolveLeadScope(ctx, s.Team, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
	if err != nil {
		return leadscope.Scope{}, fmt.Errorf("order scope: %w", err)
	}
	return scope, nil
}

// numberOrCustomer reads the search as a document number (n, when parsed), else as a customer's name; ok is
// false when it is neither.
func numberOrCustomer(n int64, parsed bool, shape searchquery.Shape, q string) (seq *int64, customer string, ok bool) {
	if parsed {
		return &n, "", true
	}
	if shape.Has(searchquery.ShapeText) && utf8.RuneCountInString(q) >= minCustomerTextChars {
		return nil, q, true
	}
	return nil, "", false
}

// CustomerGroup searches the customer accounts; a customer's id is its lead's.
func (s OrdersSearch) CustomerGroup() searchquery.Group {
	return searchquery.Group{
		Kind: "customers", Shapes: searchquery.ShapePhone | searchquery.ShapeGSTIN | searchquery.ShapeText,
		Permissions: []string{permission.IdentityPermissions.Orders.Payments.Read},
		Search: func(ctx context.Context, tenantID tenancy.ID, shape searchquery.Shape, q string, limit int) ([]searchquery.Hit, error) {
			scope, err := s.orderScope(ctx)
			if err != nil {
				return nil, err
			}
			var by ordersquery.CustomerSearch
			switch {
			case shape.Has(searchquery.ShapePhone):
				by.Phone = q
			case shape.Has(searchquery.ShapeGSTIN):
				by.GSTIN = strings.ToUpper(q)
			case utf8.RuneCountInString(q) >= minCustomerTextChars:
				by.Name = q
			default:
				return nil, nil
			}
			page, err := s.Customers.Handle(ctx, ordersquery.ListCustomerAccountsQuery{TenantID: tenantID, PageSize: limit, Scope: scope, Search: by})
			if err != nil {
				return nil, fmt.Errorf("customers: %w", err)
			}
			return hitsOf(page.Items, func(c ordersquery.CustomerAccountRow) searchquery.Hit {
				return searchquery.Hit{ID: c.CustomerLeadID, Title: c.CustomerName, Subtitle: money.FormatPaiseINR(c.OutstandingPaise)}
			}), nil
		},
	}
}

// OrderGroup searches the sales orders.
func (s OrdersSearch) OrderGroup() searchquery.Group {
	return searchquery.Group{
		Kind: "orders", Shapes: searchquery.ShapeNumber | searchquery.ShapeText,
		Permissions: []string{permission.IdentityPermissions.Orders.Orders.Read},
		Search: func(ctx context.Context, tenantID tenancy.ID, shape searchquery.Shape, q string, limit int) ([]searchquery.Hit, error) {
			n, parsed := ordersquery.OrderNumberSearch(q)
			seq, customer, ok := numberOrCustomer(n, parsed, shape, q)
			if !ok {
				return nil, nil
			}
			scope, err := s.orderScope(ctx)
			if err != nil {
				return nil, err
			}
			page, err := s.Orders.Handle(ctx, ordersquery.ListOrdersPageQuery{
				TenantID: tenantID, PageSize: limit, Scope: scope,
				Filter: ordersquery.OrderListFilter{NumberSeq: seq, Customer: customer},
			})
			if err != nil {
				return nil, fmt.Errorf("orders: %w", err)
			}
			return hitsOf(page.Items, func(o ordersquery.OrderView) searchquery.Hit {
				return searchquery.Hit{ID: o.ID, Title: o.NumberDisplay, Subtitle: o.CustomerName}
			}), nil
		},
	}
}

// QuotationGroup searches the quotations.
func (s OrdersSearch) QuotationGroup() searchquery.Group {
	p := permission.IdentityPermissions.Orders.Quotations
	return searchquery.Group{
		Kind: "quotations", Shapes: searchquery.ShapeNumber | searchquery.ShapeText,
		Permissions: []string{p.Read},
		Search: func(ctx context.Context, tenantID tenancy.ID, shape searchquery.Shape, q string, limit int) ([]searchquery.Hit, error) {
			n, parsed := ordersquery.QuotationNumberSearch(q)
			seq, customer, ok := numberOrCustomer(n, parsed, shape, q)
			if !ok {
				return nil, nil
			}
			scope, err := authn.ResolveLeadScope(ctx, s.Team, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
			if err != nil {
				return nil, fmt.Errorf("quotation scope: %w", err)
			}
			page, err := s.Quotations.Handle(ctx, ordersquery.ListQuotationsPageQuery{
				TenantID: tenantID, PageSize: limit, Scope: scope,
				Filter: ordersquery.QuotationListFilter{NumberSeq: seq, Customer: customer},
			})
			if err != nil {
				return nil, fmt.Errorf("quotations: %w", err)
			}
			return hitsOf(page.Items, func(v ordersquery.QuotationView) searchquery.Hit {
				return searchquery.Hit{ID: v.ID, Title: v.NumberDisplay, Subtitle: v.CustomerName}
			}), nil
		},
	}
}

// InvoiceGroup searches the invoices; an invoice opens through its order.
func (s OrdersSearch) InvoiceGroup() searchquery.Group {
	return searchquery.Group{
		Kind: "invoices", Shapes: searchquery.ShapeNumber | searchquery.ShapeText,
		Permissions: []string{permission.IdentityPermissions.Orders.Invoices.Read},
		Search: func(ctx context.Context, tenantID tenancy.ID, shape searchquery.Shape, q string, limit int) ([]searchquery.Hit, error) {
			f := ordersquery.InvoiceListFilter{Sort: listquery.Sort{Key: ordersquery.InvoiceSortIssued, Dir: listquery.Desc}}
			switch seq, err := strconv.ParseInt(q, 10, 64); {
			case err == nil && seq > 0:
				f.NumberSeq = seq
			case shape.Has(searchquery.ShapeNumber):
				f.Number = strings.ToUpper(q)
			case utf8.RuneCountInString(q) >= minCustomerTextChars:
				f.CustomerText = q
			default:
				return nil, nil
			}
			scope, err := s.orderScope(ctx)
			if err != nil {
				return nil, err
			}
			page, err := s.Invoices.Handle(ctx, ordersquery.ListInvoicesPageQuery{TenantID: tenantID, PageSize: limit, Scope: scope, Filter: f})
			if err != nil {
				return nil, fmt.Errorf("invoices: %w", err)
			}
			return hitsOf(page.Items, func(v ordersquery.InvoiceRowView) searchquery.Hit {
				return searchquery.Hit{ID: v.ID, Title: v.Number, Subtitle: v.CustomerName, ParentID: v.OrderID}
			}), nil
		},
	}
}

// ChequeGroup searches the cheque register by number.
func (s OrdersSearch) ChequeGroup() searchquery.Group {
	return searchquery.Group{
		Kind: "cheques", Shapes: searchquery.ShapeNumber,
		Permissions: []string{permission.IdentityPermissions.Orders.Payments.Read},
		Search: func(ctx context.Context, tenantID tenancy.ID, shape searchquery.Shape, q string, limit int) ([]searchquery.Hit, error) {
			if shape.Has(searchquery.ShapeText) {
				return nil, nil // the register searches digits
			}
			scope, err := s.orderScope(ctx)
			if err != nil {
				return nil, err
			}
			page, err := s.Cheques.Handle(ctx, ordersquery.ListChequesPageQuery{TenantID: tenantID, PageSize: limit, Scope: scope, Number: q})
			if err != nil {
				return nil, fmt.Errorf("cheques: %w", err)
			}
			return hitsOf(page.Items, func(v ordersquery.ChequeView) searchquery.Hit {
				subtitle := money.FormatPaiseINR(v.Cheque.AmountPaise())
				if bank := v.Cheque.DraweeBank(); bank != "" {
					subtitle = bank + " · " + subtitle
				}
				return searchquery.Hit{ID: v.Cheque.ID().String(), Title: v.Cheque.Number(), Subtitle: subtitle}
			}), nil
		},
	}
}

// ProductSearchGroup searches the product catalog.
func ProductSearchGroup(list inventoryquery.ListProductsPageHandler) searchquery.Group {
	p := permission.IdentityPermissions.Inventory.Catalog
	return searchquery.Group{
		Kind: "products", Shapes: searchquery.ShapeText,
		Permissions: []string{p.Read, p.Manage},
		Search: func(ctx context.Context, tenantID tenancy.ID, _ searchquery.Shape, q string, limit int) ([]searchquery.Hit, error) {
			page, err := list.Handle(ctx, inventoryquery.ListProductsPageQuery{
				TenantID: tenantID, PageSize: limit, Filter: inventoryquery.ProductListFilter{Search: q},
				Sort: listquery.Sort{Key: "name", Dir: listquery.Asc},
			})
			if err != nil {
				return nil, fmt.Errorf("products: %w", err)
			}
			return hitsOf(page.Items, func(v inventoryquery.ProductView) searchquery.Hit {
				return searchquery.Hit{ID: v.ID, Title: v.Name, Subtitle: v.SKU}
			}), nil
		},
	}
}

// BatchSearchGroup searches the batch register; a batch opens through its product.
func BatchSearchGroup(list inventoryquery.ListBatchRegisterHandler) searchquery.Group {
	p := permission.IdentityPermissions.Inventory.Stock
	return searchquery.Group{
		Kind: "batches", Shapes: searchquery.ShapeText | searchquery.ShapeNumber,
		Permissions: []string{p.Read, p.Manage},
		Search: func(ctx context.Context, tenantID tenancy.ID, _ searchquery.Shape, q string, limit int) ([]searchquery.Hit, error) {
			page, err := list.Handle(ctx, inventoryquery.ListBatchRegisterQuery{
				TenantID: tenantID, PageSize: limit, NumberPrefix: strings.ToLower(q),
				Sort: listquery.Sort{Key: "expiry", Dir: listquery.Asc},
			})
			if err != nil {
				return nil, fmt.Errorf("batches: %w", err)
			}
			return hitsOf(page.Items, func(v inventoryquery.RegisterBatchView) searchquery.Hit {
				subtitle := v.ProductName
				if !v.ExpiryDate.IsZero() {
					subtitle += " · " + v.ExpiryDate.Format("01/2006")
				}
				return searchquery.Hit{ID: v.ID, Title: v.BatchNumber, Subtitle: subtitle, ParentID: v.ProductID}
			}), nil
		},
	}
}

// SupplierSearchGroup searches the suppliers by name.
func SupplierSearchGroup(list purchasequery.ListSuppliersHandler) searchquery.Group {
	return searchquery.Group{
		Kind: "suppliers", Shapes: searchquery.ShapeText,
		Permissions: []string{permission.IdentityPermissions.Purchase.Suppliers.Read},
		Search: func(ctx context.Context, tenantID tenancy.ID, _ searchquery.Shape, q string, limit int) ([]searchquery.Hit, error) {
			page, err := list.Handle(ctx, purchasequery.ListSuppliersQuery{TenantID: tenantID, Page: purchasequery.Page{PageSize: limit, Q: q}})
			if err != nil {
				return nil, fmt.Errorf("suppliers: %w", err)
			}
			return hitsOf(page.Items, func(v purchasequery.SupplierRow) searchquery.Hit {
				return searchquery.Hit{ID: v.ID, Title: v.Name, Subtitle: v.GSTIN}
			}), nil
		},
	}
}

func hitsOf[T any](rows []T, hit func(T) searchquery.Hit) []searchquery.Hit {
	out := make([]searchquery.Hit, 0, len(rows))
	for _, r := range rows {
		out = append(out, hit(r))
	}
	return out
}
