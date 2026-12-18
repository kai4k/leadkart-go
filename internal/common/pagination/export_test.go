package pagination

// TestBinding is the binding the package's tests mint and decode under.
var TestBinding = BindTenant("pagination.test", "tenant-1")

// SealForTest seals plain JSON as a cursor of the sort under [TestBinding], the way Encode does, so a test can forge a
// well-sealed but malformed cursor (a shape check, not a seal check).
func SealForTest(plain, sort string) string {
	s, err := sealer().Seal([]byte(plain), adOf(TestBinding, sort))
	if err != nil {
		panic(err)
	}
	return s
}

// OpenForTest opens a token Encode made under [TestBinding].
func OpenForTest(token, sort string) (string, error) {
	b, err := sealer().Open(token, adOf(TestBinding, sort))
	return string(b), err
}
