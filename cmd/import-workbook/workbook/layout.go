// Package workbook is the LeadKart import workbook v1 contract: the sheet and
// column names every reader and builder of the workbook agrees on. The prose
// twin is docs/import/workbook-v1.md; a test keeps the two identical.
package workbook

// Version is the only workbook version the importer reads.
const Version = 1

// Labels on the Read me sheet: the label in column A, its value in column B.
const (
	ReadMeSheet  = "Read me"
	VersionLabel = "Workbook version" // the value 1
	SourceLabel  = "Source system"
	YearLabel    = "Financial year"
	CutOverLabel = "Cut-over date"
)

// Type is how a cell's value is read.
type Type string

const (
	// Text is free text.
	Text Type = "text"
	// Money is rupees, at most 2 decimals.
	Money Type = "money"
	// Whole is a whole number.
	Whole Type = "whole"
	// Date is YYYY-MM-DD or an Excel date.
	Date Type = "date"
	// Month is YYYY-MM.
	Month Type = "month"
	// YesNo is Yes or No.
	YesNo Type = "yesno"
	// Choice is one of the column's listed values.
	Choice Type = "choice"
)

// Column is one column of a sheet.
type Column struct {
	Name     string // header text, exact
	Member   string // JSON member of the kind's row; "" for an information column
	Type     Type
	Required bool // only Source key and the sheet's name column
	// RequiredWhen is the condition, in words, on which a column is required on some rows only
	// ("Entry is Bill": an opening difference has no bill number). Required is then false: the sheet
	// is read without the column and Go judges each row.
	RequiredWhen string
	Choices      []string
}

// Info is true for an information column (Notes, Filled from): read for the person, never sent to Go.
func (c Column) Info() bool { return c.Member == "" }

// Sheet is one sheet of the workbook, imported as one bulk-import kind.
type Sheet struct {
	Name       string
	Kind       string // suppliers | products | batches | customer_accounts | opening_bills
	NameColumn string
	Columns    []Column
}

// Column returns the sheet's column with the exact header name.
func (s Sheet) Column(name string) (Column, bool) {
	for _, c := range s.Columns {
		if c.Name == name {
			return c, true
		}
	}
	return Column{}, false
}

func text(name, member string) Column  { return Column{Name: name, Member: member, Type: Text} }
func money(name, member string) Column { return Column{Name: name, Member: member, Type: Money} }
func whole(name, member string) Column { return Column{Name: name, Member: member, Type: Whole} }
func date(name, member string) Column  { return Column{Name: name, Member: member, Type: Date} }
func choice(name, member string, choices ...string) Column {
	return Column{Name: name, Member: member, Type: Choice, Choices: choices}
}

func required(c Column) Column {
	c.Required = true
	return c
}

func requiredWhen(c Column, condition string) Column {
	c.RequiredWhen = condition
	return c
}

// sheet frames the columns with Source key first and Notes, Filled from last.
func sheet(name, kind, nameColumn string, cols ...Column) Sheet {
	all := []Column{required(text("Source key", "source_key"))}
	all = append(all, cols...)
	all = append(all, Column{Name: "Notes", Type: Text}, Column{Name: "Filled from", Type: Text})
	return Sheet{Name: name, Kind: kind, NameColumn: nameColumn, Columns: all}
}

// V1 returns the v1 sheets in link order: a link only points at an earlier sheet.
func V1() []Sheet {
	return []Sheet{
		sheet("Suppliers", "suppliers", "Name",
			required(text("Name", "name")),
			choice("Kind", "kind", "Manufacturer", "Supplier", "Packing", "Other"),
			text("Address 1", "address_1"),
			text("Address 2", "address_2"),
			text("Address 3", "address_3"),
			text("City", "city"),
			text("PIN", "pincode"),
			text("State", "state"),
			text("GSTIN", "gstin"),
			text("PAN", "pan"),
			text("Drug licence", "drug_licence"),
			text("Manufacturing licence", "mfg_licence"),
			text("Mobile", "phone"),
			text("Email", "email"),
			whole("Payment terms (days)", "payment_terms_days"),
			choice("Status", "status", "Active", "Inactive"),
		),
		sheet("Products", "products", "Name",
			required(text("Name", "name")),
			text("SKU", "sku"),
			text("Packing", "pack_size"),
			text("Dosage form", "dosage_form"),
			text("HSN", "hsn_code"),
			text("GST %", "gst_percent"),
			Column{Name: "Own brand", Member: "own_brand", Type: YesNo},
			text("Status", "status"),
			text("Category", "category"),
			text("Salt / composition", "composition"),
			text("Drug schedule", "drug_schedule"),
			money("Sale rate (₹)", "default_sale_rate"),
			text("Contract manufacturer", "manufacturer"),
			text("Contract manufacturer key", "manufacturer_key"),
		),
		sheet("Batches", "batches", "Batch number",
			text("Product key", "product_key"),
			required(text("Batch number", "batch_number")),
			Column{Name: "Expiry (YYYY-MM)", Member: "expiry", Type: Month},
			date("Mfg date", "manufacture_date"),
			money("MRP (₹)", "mrp"),
			money("Purchase rate (₹)", "purchase_price"),
			whole("Opening stock", "opening_stock"),
			text("Manufacturer", "manufacturer_name"),
			text("Manufacturer key", "manufacturer_key"),
			text("Manufacturing licence", "manufacturing_licence_number"),
		),
		sheet("Customers", "customer_accounts", "Name",
			required(text("Name", "name")),
			text("Contact name", "contact_person"),
			text("Address 1", "address_line1"),
			text("Address 2", "address_line2"),
			text("City", "city"),
			text("District", "district"),
			text("PIN", "pincode"),
			text("State", "state"),
			text("GSTIN", "gstin"),
			text("PAN", "pan"),
			text("Drug licence numbers", "drug_licence_numbers"),
			text("Mobile", "phone"),
			text("Email", "email"),
			money("Credit limit (₹)", "credit_limit"),
			whole("Terms (days)", "terms_days"),
			text("Business type", "business_type"),
			text("Medicine system", "medicine_system"),
		),
		sheet("Open bills", "opening_bills", "Bill number",
			choice("Party kind", "party_kind", "Customer", "Supplier"),
			text("Party key", "party_key"),
			choice("Entry", "entry", "Bill", "Opening difference"),
			requiredWhen(text("Bill number", "bill_number"), "Entry is Bill"),
			date("Bill date", "bill_date"),
			date("Due date", "due_date"),
			money("Bill amount (₹)", "bill_amount"),
			money("Open amount (₹)", "open_amount"),
		),
	}
}
