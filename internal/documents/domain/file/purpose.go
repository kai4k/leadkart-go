package file

import (
	"github.com/leadkart/leadkart-go/internal/common/permission"
)

// Purpose says what an uploaded file is for; it decides who reads and who uploads it.
type Purpose string

// The purposes of an uploaded file.
const (
	PurposeLetterheadLogo Purpose = "letterhead_logo"
	PurposeSignature      Purpose = "signature"
	PurposeEmployee       Purpose = "employee_document"
)

// The limits of a letterhead picture: the size of the upload and of the PNG kept, and its side in
// pixels.
const (
	MaxBytes int64 = 1 << 20
	MaxSide        = 4096
)

// The limits of an employee document.
const (
	EmployeeMaxBytes int64 = 5 << 20
	EmployeeMaxSide        = 8000
)

// Kind is a kind of content a purpose accepts.
type Kind string

// The kinds of content.
const (
	KindImage Kind = "image"
	KindPDF   Kind = "pdf"
)

// PurposeRule is what a purpose allows.
type PurposeRule struct {
	ReadPermission  string
	WritePermission string
	MaxBytes        int64
	MaxSide         int
	Kinds           []Kind
	// Served says the files routes answer it; an unserved file is read through its owner's routes.
	Served bool
}

var letterheadRule = PurposeRule{
	ReadPermission:  permission.IdentityPermissions.CompanySettings.Read,
	WritePermission: permission.IdentityPermissions.CompanySettings.Manage,
	MaxBytes:        MaxBytes,
	MaxSide:         MaxSide,
	Kinds:           []Kind{KindImage},
	Served:          true,
}

// Purposes is the rule of each purpose; a purpose not named here does not exist.
var Purposes = map[Purpose]PurposeRule{
	PurposeLetterheadLogo: letterheadRule,
	PurposeSignature:      letterheadRule,
	PurposeEmployee: {
		WritePermission: permission.IdentityPermissions.Users.Employment.Manage,
		MaxBytes:        EmployeeMaxBytes,
		MaxSide:         EmployeeMaxSide,
		Kinds:           []Kind{KindImage, KindPDF},
	},
}
