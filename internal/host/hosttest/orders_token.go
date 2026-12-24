//go:build integration

package hosttest

// tokenOrder is one company's order waiting for its token, read and paid through the http fixture.
type TokenOrder struct {
	F       HTTPFixture
	Owner   RegisteredTenant
	Lead    string
	OrderID string
	Path    string
}
