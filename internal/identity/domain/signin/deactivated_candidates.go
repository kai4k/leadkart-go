package signin

// SwitchedOff splits the candidates whose login the password matched into the Active ones and the
// switched-off (Inactive) ones, and decides whether the right password is answered as "switched
// off": it matched the login of a switched-off membership and no Active one's (review M7; ADR 0079
// amendment). The attempt is then no guess and its count is cleared on those logins; a membership
// that has left is never a candidate, so its password keeps the ordinary refusal.
func SwitchedOff(matched []Candidate) (active, inactive []Candidate, off bool) {
	for _, c := range matched {
		if c.Active {
			active = append(active, c)
		} else {
			inactive = append(inactive, c)
		}
	}
	return active, inactive, len(active) == 0 && len(inactive) > 0
}
