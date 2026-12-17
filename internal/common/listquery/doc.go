// Package listquery is the one grammar of a list's query (ADR 00NN, list sort and filter): the sort a
// list offers (`sort=key:dir`), multi-value filters (repeated params), civil date ranges, paise
// amount ranges, flags, owner and team filters, and prefix and phone search. A list declares its
// [ListSpec] once in its ports package; its list handler and its export handler parse through it:
// every parser is a *ListSpec method. The registry seals every registered spec at startup ([Seal]);
// every parser refuses any other spec (never sealed, a copy, or changed since) with
// [ErrSpecNotRegistered], and a filter key its spec does not declare with [ErrUndeclaredFilter]: both
// the handler's fault, a 500, and a panic under tests.
//
// A refusal is a *[Error] carrying its RFC 9457 code (`invalid_sort`, `sort_not_offered`,
// `too_many_values`, `invalid_filter`, `invalid_<f>_from|to|range|min|max`, `phone_query_too_short`,
// `search_query_too_short`, `search_query_too_long`); httpanswer.ListQueryProblem answers it.
//
// A kernel leaf: the standard library and pagination only, no I/O, no module. Turning a civil date
// into an instant (the company's business-day offset) and a member into its subtree are the caller's.
package listquery
