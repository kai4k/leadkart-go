package crmlead

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/gst"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/pan"
)

// The refusals of a customer's billing fields, each wrapped together with [ErrInvalid].
var (
	ErrGSTINStateMismatch = errors.New("state code is not the GSTIN's state")
	ErrGSTINPANMismatch   = errors.New("PAN is not the GSTIN's PAN")
	ErrPANInvalid         = errors.New("pan invalid")
	ErrEmailInvalid       = errors.New("email invalid")
)

const emailMax = 254

// fixByGSTIN makes the state and the PAN agree with a valid GSTIN. A field the caller did not fill
// (not named, or sent empty) takes the GSTIN's value; a filled one must equal it. A GSTIN that is
// not one is left for [validateCustomerColumns] to refuse.
func fixByGSTIN(p *Profile, stateNamed, panNamed bool) error {
	n, err := gst.New(p.GSTIN)
	if err != nil {
		return nil
	}
	// a GSTIN may carry a retired state code, which a lead's state cannot be: the state stays
	if code := n.String()[:2]; gststate.IsCurrentCode(code) {
		switch {
		case !stateNamed || p.StateCode == "":
			p.StateCode = code
		case p.StateCode != code:
			return fmt.Errorf("%w: %w: the GSTIN is of state %s, not %s", ErrInvalid, ErrGSTINStateMismatch, code, p.StateCode)
		}
	}
	switch {
	case !panNamed || p.Extra.PanNumber == "":
		p.Extra.PanNumber, p.Extra.HasPan = n.PAN(), true
	case p.Extra.PanNumber != n.PAN():
		return fmt.Errorf("%w: %w", ErrInvalid, ErrGSTINPANMismatch)
	}
	return nil
}

// validateBilling checks a PAN and an email a person typed; the PAN of the GSTIN beside it is taken as
// given, whatever its entity letter. It is not part of [validateProfile]: a
// purchased lead keeps what the Platform form carried, and editing another field must not refuse it.
func validateBilling(p Profile, checkPAN, checkEmail bool) error {
	if n, err := gst.New(p.GSTIN); checkPAN && p.Extra.PanNumber != "" && (err != nil || p.Extra.PanNumber != n.PAN()) {
		if _, err := pan.New(p.Extra.PanNumber); err != nil {
			return fmt.Errorf("%w: %w: %w", ErrInvalid, ErrPANInvalid, err)
		}
	}
	if checkEmail && p.Extra.Email != "" {
		local, host, found := strings.Cut(p.Extra.Email, "@")
		if !found || local == "" || host == "" || strings.Contains(host, "@") ||
			utf8.RuneCountInString(p.Extra.Email) > emailMax || strings.ContainsRune(p.Extra.Email, 0) {
			return fmt.Errorf("%w: %w", ErrInvalid, ErrEmailInvalid)
		}
	}
	return nil
}
