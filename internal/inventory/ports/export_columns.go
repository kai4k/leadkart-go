package ports

import (
	"cmp"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// exportColumn is one column of a list's file; a KindMoney or KindQuantity one may be summed.
func exportColumn[T any](key, label string, kind tablehttp.Kind, priority int, value func(T) tablehttp.Cell) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a list's row view; it is only handed to value.
	return tablehttp.Column[T]{ColumnMeta: tablehttp.ColumnMeta{Key: key, Label: label, Kind: kind, Priority: priority}, Value: value}
}

// moneyOrEmpty is an amount the record may not have.
func moneyOrEmpty(paise *int64) tablehttp.Cell {
	if paise == nil {
		return tablehttp.Empty(tablehttp.KindMoney)
	}
	return tablehttp.Money(*paise)
}

func productExportColumns(int) []tablehttp.Column[query.ProductView] {
	type row = query.ProductView
	text := func(key, label string, priority int, value func(row) string) tablehttp.Column[row] {
		return exportColumn(key, label, tablehttp.KindText, priority, func(v row) tablehttp.Cell { return tablehttp.Text(value(v)) })
	}
	return []tablehttp.Column[row]{
		text("name", "Name", 1, func(v row) string { return v.Name }),
		text("sku", "SKU", 1, func(v row) string { return v.SKU }),
		text("category", "Category", 2, func(v row) string { return v.ProductCategory }),
		text("hsn", "HSN", 2, func(v row) string { return v.HSNCode }),
		exportColumn("gst_rate", "GST rate", tablehttp.KindRate, 2, func(v row) tablehttp.Cell {
			if v.GSTRateBps == nil {
				return tablehttp.Empty(tablehttp.KindRate)
			}
			return tablehttp.Rate(*v.GSTRateBps)
		}),
		text("pack", "Pack", 2, func(v row) string { return v.PackSize }),
		text("dosage_form", "Dosage form", 3, func(v row) string { return v.DosageForm }),
		text("schedule", "Schedule", 3, func(v row) string { return v.DrugScheduleLabel }),
		exportColumn("sale_rate", "Sale rate", tablehttp.KindMoney, 2, func(v row) tablehttp.Cell { return tablehttp.Money(v.DefaultSaleRatePaise) }),
		exportColumn("on_hand", "On hand", tablehttp.KindQuantity, 1, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.StockOnHand) }),
		exportColumn("reorder_level", "Reorder level", tablehttp.KindQuantity, 3, func(v row) tablehttp.Cell { return tablehttp.Quantity(int64(v.ReorderLevel)) }),
		text("status", "Status", 2, func(v row) string {
			if v.IsActive {
				return "Active"
			}
			return "Inactive"
		}),
	}
}

func batchExportColumns(offsetMinutes int) []tablehttp.Column[query.RegisterBatchView] {
	type row = query.RegisterBatchView
	text := func(key, label string, priority int, value func(row) string) tablehttp.Column[row] {
		return exportColumn(key, label, tablehttp.KindText, priority, func(v row) tablehttp.Cell { return tablehttp.Text(value(v)) })
	}
	quantity := func(key, label string, priority int, value func(row) int64) tablehttp.Column[row] {
		return exportColumn(key, label, tablehttp.KindQuantity, priority, func(v row) tablehttp.Cell { return tablehttp.Quantity(value(v)) })
	}
	money := func(key, label string, priority int, value func(row) *int64) tablehttp.Column[row] {
		return exportColumn(key, label, tablehttp.KindMoney, priority, func(v row) tablehttp.Cell { return moneyOrEmpty(value(v)) })
	}
	// what the units on hand are worth at a price; empty without the price
	value := func(key, label string, price func(row) *int64) tablehttp.Column[row] {
		c := money(key, label, 2, func(v row) *int64 {
			p := price(v)
			if p == nil {
				return nil
			}
			total := *p * v.QuantityOnHand
			return &total
		})
		c.Total = true
		return c
	}
	return []tablehttp.Column[row]{
		text("medicine", "Medicine", 1, func(v row) string { return v.ProductName }),
		// the import row names a batch that has no number yet
		text("batch_number", "Batch number", 1, func(v row) string { return cmp.Or(v.BatchNumber, v.SourceKey) }),
		exportColumn("manufactured", "Manufactured", tablehttp.KindDate, 3, func(v row) tablehttp.Cell { return tablehttp.Date(v.ManufactureDate) }),
		exportColumn("expiry", "Expiry", tablehttp.KindDate, 1, func(v row) tablehttp.Cell { return tablehttp.Date(v.ExpiryDate) }),
		exportColumn("last_sellable_day", "Last sellable day", tablehttp.KindDate, 3, func(v row) tablehttp.Cell { return tablehttp.Date(v.LastSellableDay) }),
		text("manufacturer", "Manufacturer", 2, func(v row) string { return v.ManufacturerName }),
		text("licence", "Mfg licence", 3, func(v row) string { return v.ManufacturingLicenceNumber }),
		quantity("on_hand", "On hand", 1, func(v row) int64 { return v.QuantityOnHand }),
		quantity("reserved", "Reserved", 3, func(v row) int64 { return v.QuantityReserved }),
		quantity("quarantined", "Not for sale", 3, func(v row) int64 { return v.QuantityQuarantined }),
		quantity("available", "Available", 2, func(v row) int64 { return v.QuantityAvailable }),
		quantity("unsellable", "Unsellable", 3, func(v row) int64 { return v.QuantityUnsellable }),
		money("mrp", "MRP", 2, func(v row) *int64 { return v.MRPPaise }),
		money("purchase_price", "Purchase price", 3, func(v row) *int64 { return v.PurchasePricePaise }),
		value("mrp_value", "Value at MRP", func(v row) *int64 { return v.MRPPaise }),
		value("cost_value", "Value at cost", func(v row) *int64 { return v.PurchasePricePaise }),
		exportColumn("received", "Received", tablehttp.KindDate, 3, func(v row) tablehttp.Cell {
			return tablehttp.Date(expiry.BusinessDay(v.CreatedAt, offsetMinutes))
		}),
	}
}
