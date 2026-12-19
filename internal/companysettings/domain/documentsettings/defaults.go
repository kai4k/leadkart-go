package documentsettings

// DefaultSignatoryTitle is what a signature is printed under until the company says otherwise.
const DefaultSignatoryTitle = "Authorised signatory"

// DefaultDeclaration is the declaration a new company prints.
const DefaultDeclaration = "We declare that this invoice shows the actual price of the goods described and that all particulars are true and correct."

// defaultCopyLabels lists the kinds whose copies a company may name, with the labels each starts
// with: tax documents follow CGST rule 48 (and 55 for the job-work challan). A document kind that
// takes configurable labels must be listed here.
func defaultCopyLabels() map[string][]string {
	supplierPair := []string{"Original for recipient", "Duplicate for supplier"}
	return map[string][]string{
		"invoice":          {"Original for recipient", "Duplicate for transporter", "Triplicate for supplier"},
		"credit-note":      supplierPair,
		"debit-note":       append([]string(nil), supplierPair...),
		"job-work-challan": {"Original for consignee", "Duplicate for transporter", "Triplicate for consigner"},
		"packing-slip":     {"Original", "Duplicate"},
	}
}

// Defaults are the settings of a company that has saved none.
func Defaults() Fields {
	return Fields{SignatoryTitle: DefaultSignatoryTitle, Declaration: DefaultDeclaration, CopyLabels: defaultCopyLabels()}
}
