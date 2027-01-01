// Command gentest writes a synthetic v1 import workbook (workbooktest.Build) for an end-to-end run:
//
//	go run ./cmd/import-workbook/workbooktest/gentest -seed 20261209 -out D:/tmp/wb-http/synthetic-v1.xlsx
//
// It holds no real customer data. The directory ends in "test" because it links the test helper
// package workbooktest, which only test tooling may (TestArch_NoProductionCodeImportsATestHelperPackage).
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/leadkart/leadkart-go/cmd/import-workbook/workbooktest"
)

func main() {
	seed := flag.Int64("seed", 20261209, "the generator's seed")
	out := flag.String("out", "synthetic-v1.xlsx", "the workbook to write")
	problems := flag.Bool("problems", true, "add one row of each problem class")
	size := workbooktest.Size{Suppliers: 20, Products: 60, BatchesPerProduct: 2, Customers: 40, BillsPerParty: 2}
	flag.IntVar(&size.Suppliers, "suppliers", size.Suppliers, "suppliers")
	flag.IntVar(&size.Products, "products", size.Products, "products")
	flag.IntVar(&size.BatchesPerProduct, "batches-per-product", size.BatchesPerProduct, "batches of each product")
	flag.IntVar(&size.Customers, "customers", size.Customers, "customers")
	flag.IntVar(&size.BillsPerParty, "bills-per-party", size.BillsPerParty, "open bills of each customer and supplier")
	flag.Parse()
	size.Problems = *problems
	f := workbooktest.Build(*seed, size)
	if err := workbooktest.Save(f, *out); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "gentest: %v\n", err)
		os.Exit(1)
	}
	_, _ = fmt.Fprintf(os.Stdout, "wrote %s\n", *out)
}
