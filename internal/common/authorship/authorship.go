// Package authorship holds the one rule of the house author pair that two modules share: a document has exactly one author,
// a member or LeadKart's operator person, and the session membership of an operator's work is never stored as the author.
package authorship

// Member is the member to store as a document's author: the session membership (which also allocates its number), or none
// when LeadKart's operator person authored it (operatorPersonID set). ID is any string-kinded membership id.
func Member[ID ~string](session ID, operatorPersonID string) ID {
	if operatorPersonID != "" {
		var none ID
		return none
	}
	return session
}
