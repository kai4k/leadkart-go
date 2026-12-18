package pagination

// SealForTest seals plain JSON as a cursor of the sort, the way Encode does, so a test can forge a
// well-sealed but malformed cursor (a shape check, not a seal check).
func SealForTest(plain, sort string) string {
	s, err := sealer().Seal([]byte(plain), sort)
	if err != nil {
		panic(err)
	}
	return s
}

// OpenForTest opens a token Encode made.
func OpenForTest(token, sort string) (string, error) {
	b, err := sealer().Open(token, sort)
	return string(b), err
}
