package person

import "github.com/leadkart/leadkart-go/internal/identity/domain/tenant"

// BoundedPassword returns the password to hash and whether it was over the size bound. Every
// password was bounded when it was set ([tenant.MaxPasswordBytes]), so an over-long one cannot be
// the stored one: it is never passed to the real hash, only its first MaxPasswordBytes bytes go to
// the dummy hash, and the attempt is answered as a wrong password on every branch.
func BoundedPassword(password string) (string, bool) {
	if len(password) > tenant.MaxPasswordBytes {
		return password[:tenant.MaxPasswordBytes], true
	}
	return password, false
}
