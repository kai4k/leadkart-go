package company

// Licence is one of the company's drug licences valid on the day of the document.
type Licence struct {
	Forms  []string `json:"forms"`
	Number string   `json:"number"`
	// ValidTo is "YYYY-MM-DD", "" for a licence with no end.
	ValidTo string `json:"valid_to"`
}

// Seller is the company as it printed itself.
type Seller struct {
	LegalName       string    `json:"legal_name"`
	DisplayName     string    `json:"display_name"`
	Street          string    `json:"street"`
	City            string    `json:"city"`
	District        string    `json:"district"`
	Pincode         string    `json:"pincode"`
	StateCode       string    `json:"state_code"`
	GSTIN           string    `json:"gstin"`
	PAN             string    `json:"pan"`
	Phone           string    `json:"phone"`
	Email           string    `json:"email"`
	Website         string    `json:"website"`
	Licences        []Licence `json:"licences"`
	LogoFileID      string    `json:"logo_file_id"`
	SignatureFileID string    `json:"signature_file_id"`
	SignatoryName   string    `json:"signatory_name"`
	SignatoryTitle  string    `json:"signatory_title"`
}

// Supplier is the supplier or job worker a document is addressed to.
type Supplier struct {
	Name        string `json:"name"`
	Address     string `json:"address"`
	StateCode   string `json:"state_code"`
	GSTIN       string `json:"gstin"`
	PAN         string `json:"pan"`
	DrugLicence string `json:"drug_licence"`
	MfgLicence  string `json:"mfg_licence"`
	Phone       string `json:"phone"`
	Email       string `json:"email"`
}

// Parties are the two sides of a purchase document as it recorded them when issued, so a reprint and a return show
// them as they stood then.
type Parties struct {
	Seller   Seller
	Supplier Supplier
}
