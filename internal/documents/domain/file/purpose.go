package file

import "github.com/leadkart/leadkart-go/internal/identity/domain/permission"

// Purpose says what an uploaded image is for; it decides who reads and who uploads it.
type Purpose string

// The purposes of an uploaded image.
const (
	PurposeLetterheadLogo Purpose = "letterhead_logo"
	PurposeSignature      Purpose = "signature"
)

// The limits every purpose shares: the size of the upload and of the PNG kept, and the side of
// the picture in pixels.
const (
	MaxBytes int64 = 1 << 20
	MaxSide        = 4096
)

// PurposeRule is what a purpose allows.
type PurposeRule struct {
	ReadPermission  string
	WritePermission string
	MaxBytes        int64
	MaxSide         int
}

var letterheadRule = PurposeRule{
	ReadPermission:  permission.IdentityPermissions.CompanySettings.Read,
	WritePermission: permission.IdentityPermissions.CompanySettings.Manage,
	MaxBytes:        MaxBytes,
	MaxSide:         MaxSide,
}

// Purposes is the rule of each purpose; a purpose not named here does not exist.
var Purposes = map[Purpose]PurposeRule{
	PurposeLetterheadLogo: letterheadRule,
	PurposeSignature:      letterheadRule,
}
