package pagination

import (
	"errors"
	"slices"
	"strconv"
)

// Binding is what a list's cursors are bound to besides their sort: the list's key and, for a tenant's list, the tenant. It is part of what the seal
// authenticates, so a cursor of another list or of another company is [ErrInvalidCursor] instead of a quiet position in the wrong list. Every mint
// ([Encode], [BuildPage], [BuildWalkPage]) and every decode ([DecodeFor], [Decode], [DecodeSequence]) takes one, so a list cannot go without.
// The zero Binding binds nothing and is refused when a cursor is minted.
type Binding struct{ ad string }

// bindSep separates the parts of a binding and the binding from the sort in what the seal authenticates (no list key, UUID or sort holds it).
const bindSep = "\x1f"

// ErrUnbound is a cursor minted with the zero [Binding]: a programming error, a list that forgot to bind (the compiler cannot see a zero value).
var ErrUnbound = errors.New("pagination: a cursor needs the list's binding")

// BindTenant binds the cursors of a tenant's list: the list's key (the registered spec's, "orders.receipts") and the tenant the read is scoped to.
func BindTenant[T ~string](list string, tenantID T) Binding { // tenant.ID, tenancy.ID and a plain string all bind
	if list == "" || tenantID == "" {
		return Binding{}
	}
	return Binding{ad: list + "|" + string(tenantID)}
}

// BindPerson binds the cursors of a person's own list (what one person did, in whichever company they are signed in to): the list's key and the person.
func BindPerson[T ~string](list string, personID T) Binding {
	if list == "" || personID == "" {
		return Binding{}
	}
	return Binding{ad: list + "|person|" + string(personID)}
}

// BindPlatform binds the cursors of a platform-wide list (no tenant): the list's key alone.
func BindPlatform(list string) Binding {
	if list == "" {
		return Binding{}
	}
	return Binding{ad: list}
}

// valid says the binding names a list.
func (b Binding) valid() bool { return b.ad != "" }

// adOf is the text the seal authenticates: the binding and the sort.
func adOf(b Binding, key string) string { return b.ad + bindSep + key }

// With adds the list's filters, given as name, value pairs, to the binding: a cursor minted under one filter is
// [ErrInvalidCursor] under another. The order of the pairs does not matter and an empty value is a filter not set.
func (b Binding) With(pairs ...string) Binding {
	if !b.valid() {
		return b
	}
	set := make([]string, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			set = append(set, pairs[i]+"="+strconv.Quote(pairs[i+1])) // quoted: no value forges a separator
		}
	}
	slices.Sort(set)
	for _, p := range set {
		b.ad += bindSep + p
	}
	return b
}
