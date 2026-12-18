// Package pagination provides cursor (keyset) pagination primitives
// shared across modules per ADR 0038.
//
// Wire shape (Stripe / Google AIP-158 convergent):
//
//	GET /v1/users?cursor=<opaque>&page_size=50
//
//	200 OK
//	{
//	  "items":       [ ... ],
//	  "has_more":    true,
//	  "next_cursor": "q83v..."
//	}
//
// The cursor is AES-256-GCM sealed JSON of [Cursor] (seal.go): opaque to clients and unreadable, so a
// cursor that stands on a row the caller may not see discloses nothing. Per-endpoint cursor shape may
// carry additional fields by embedding [Cursor] or by writing a peer encoder; clients must treat it as
// a blob and never introspect.
//
// Sort tuple is always (sort_value, id) for tiebreak stability — two
// rows sharing a sort_value would cause page-boundary skips or
// duplicates without the secondary id ordering (Markus Winand
// "Use the Index, Luke" canon).
//
// This package has zero project-internal imports so it can be used
// from any module without coupling.
package pagination

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Page is the canonical wire shape for a paginated list response.
//
// has_more / next_cursor are the only two pieces of metadata exposed.
// Total counts are intentionally NOT included per ADR 0038 (computing
// total under RLS is an O(n) scan that doesn't pay rent).
type Page[T any] struct { // arch-test:bare-any-generic — pure container; T need not be comparable.
	Items      []T    `json:"items"`
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// CursorVersion is the version every cursor this API issues carries (ADR 0089, cursor v2). A cursor
// of another version (one issued before the deploy that shipped v2 has none) is ErrInvalidCursor:
// pre-launch there is no compatibility shim, the web restarts the list from its first page.
const CursorVersion uint8 = 2

// MaxCursorText is the longest text sort value a cursor carries, in bytes: [Encode] refuses a longer
// one ([ErrCursorTooLong], a server fault) and [DecodeFor] refuses one too ([ErrInvalidCursor]), so
// the API never mints a cursor it would refuse.
//
// What bounds it: 4 bytes (UTF-8 at worst) × the longest text sort-key value, plus headroom. The
// longest stored text key is a lead's contact_name_key, lower(contact_name) of at most 200 characters
// (its CHECK): at most 800 bytes (600 in Devanagari). The JSON envelope (version, key, id) and
// base64 come on top of the value and are not counted here. A list that sorts by a longer text
// column raises this with it; its reader's tests fail at Encode first.
const MaxCursorText = 1024

// Cursor is the typed payload encoded into the opaque base64 token.
//
// Key names the sort the cursor was issued for ("<key>:<dir>"; "" for a list's single fixed order),
// so a cursor replayed against another sort is refused instead of silently skipping rows. The value
// slots hold the sort value of the row the cursor stands on, typed by the sort's [ValueKind]:
// SortValue a time or date, Num a money, quantity or rank, Text a stored text key; the two-value
// keys (rank, then time) use Num and SortValue. Null says that row has no sort value: the walk is in
// the null segment of a nullable sort, where only ID is compared, and no value slot is set (nulls
// are a cursor state, never a placeholder value). ID is the tiebreaker (a UUIDv7 in LeadKart).
//
// Per ADR 0038 the wire token is opaque: clients treat it as a blob and never introspect.
type Cursor struct {
	V         uint8     `json:"v"`
	Key       string    `json:"k,omitempty"`
	SortValue time.Time `json:"s,omitzero"`
	Num       *int64    `json:"n,omitzero"`
	Text      *string   `json:"t,omitzero"`
	Null      bool      `json:"z,omitempty"`
	ID        string    `json:"i"`
	// Bind is what a list that binds its cursors adds to the sort the seal authenticates: its key and the tenant (never on the wire, never in the token).
	// A cursor of another list or tenant then fails to open, instead of quietly standing on a position of the wrong list. [DecodeBound] takes it back.
	Bind string `json:"-"`
}

// adOf is the text the seal authenticates: the bound list and tenant (if any) and the sort.
func adOf(bind, key string) string {
	if bind == "" {
		return key
	}
	return bind + "\x1f" + key
}

// isZero reports a cursor that carries nothing: the first page.
func (c Cursor) isZero() bool {
	return c.ID == "" && c.Key == "" && c.SortValue.IsZero() && c.Num == nil && c.Text == nil && !c.Null
}

// ValueKind names the typed value a sort's cursor carries. A kind marked [ValueKind.Nullable] also
// takes a cursor on a row with no sort value (the null segment).
type ValueKind uint8

const (
	// ValueNone is an id-only order: the cursor carries no sort value.
	ValueNone ValueKind = iota
	// ValueTime is a time or date sort: SortValue.
	ValueTime
	// ValueNum is a money, quantity or rank sort: Num.
	ValueNum
	// ValueText is a stored text key sort: Text.
	ValueText
	// ValueTimeNum is a two-value key, a rank then a time: Num and SortValue.
	ValueTimeNum

	nullableBit ValueKind = 1 << 7
)

// Nullable marks a kind whose sort value may be null: a cursor on a null row (Null, the id alone) is
// valid for it. Without it a null-segment cursor is refused.
func (k ValueKind) Nullable() ValueKind { return k | nullableBit }

// IsNullable reports whether the kind was marked [ValueKind.Nullable].
func (k ValueKind) IsNullable() bool { return k&nullableBit != 0 }

func (k ValueKind) base() ValueKind { return k &^ nullableBit }

// ErrCursorTooLong is [Encode] refusing a cursor whose text value is over [MaxCursorText]: a server
// fault (the list sorts by a text longer than the cap allows), answered as a 500, never as the
// client's 400 invalid_cursor.
var ErrCursorTooLong = errors.New("pagination: cursor text over the cap")

// ErrInvalidCursor surfaces when a client supplies a cursor this API did not issue for the list and
// sort it is replayed against. HTTP handlers map it to 400 invalid_cursor.
var ErrInvalidCursor = errors.New("pagination: invalid cursor")

// Encode serialises a Cursor as a sealed (AES-256-GCM, see seal.go) URL-safe base64 token, stamped with [CursorVersion].
//
// Empty / zero cursor returns "" — used to signal "first page" or
// "this is the last page" depending on direction. A text value over [MaxCursorText] is
// [ErrCursorTooLong]: the API never mints a cursor [DecodeFor] would refuse.
func Encode(c Cursor) (string, error) {
	if c.isZero() {
		return "", nil
	}
	if c.Text != nil && len(*c.Text) > MaxCursorText {
		return "", fmt.Errorf("%w: %d bytes, the cap is %d", ErrCursorTooLong, len(*c.Text), MaxCursorText)
	}
	c.V = CursorVersion
	raw, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("pagination: encode cursor: %w", err)
	}
	return sealer().Seal(raw, adOf(c.Bind, c.Key))
}

// DecodeFor parses a cursor issued for the sort key ("<key>:<dir>", "" for a fixed order) whose
// values are of the given kind. An empty raw (or the empty object a client may echo) is the first
// page: the zero Cursor, no error.
//
// It refuses, with ErrInvalidCursor (wrapped), a cursor that is not base64 JSON, of another version,
// issued for another sort, with an id that is not a canonical UUID, missing the value its kind needs,
// holding a value its kind does not, or holding a text over 1024 bytes. A null-segment cursor (Null)
// holds the id alone, and only a nullable kind takes it; a keyed cursor with no value and no Null is
// refused (a value stripped from it must not skip the rest of the non-null segment). Under the fixed
// order (key "") an id alone is the null row, the rule [Decode] keeps. The decoded cursor of a null
// row always has Null set. The shape is checked here, once, for every
// list, so no reader turns a tampered cursor into a 500 (review G5 RG2-M6).
func DecodeFor(raw, key string, kind ValueKind) (Cursor, error) {
	return decode(raw, "", key, kind, validUUID)
}

// DecodeBound is [DecodeFor] for a list whose cursors are bound to its key and the tenant (see [Cursor].Bind): the cursor opens only for the bind it was
// issued with, so a cursor of another list or tenant is [ErrInvalidCursor].
func DecodeBound(raw, bind, key string, kind ValueKind) (Cursor, error) {
	return decode(raw, bind, key, kind, validUUID)
}

// Decode is [DecodeFor] for a list on its single fixed time order: DecodeFor(raw, "", ValueTime.Nullable()).
// A cursor of an id alone is the null segment of that order (a product's batches, no expiry).
func Decode(s string) (Cursor, error) {
	return decode(s, "", "", ValueTime.Nullable(), validUUID)
}

// DecodeSequence is [Decode] for a list keyed by a version number instead of a UUID (the company
// settings history): the id must be a positive integer.
func DecodeSequence(s string) (Cursor, error) {
	return decode(s, "", "", ValueTime.Nullable(), func(id string) bool {
		n, err := strconv.ParseInt(id, 10, 64)
		return err == nil && n > 0 && strconv.FormatInt(n, 10) == id
	})
}

func validUUID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id
}

func decode(s, bind, key string, kind ValueKind, validID func(string) bool) (Cursor, error) {
	if s == "" {
		return Cursor{}, nil
	}
	if echo, err := base64.RawURLEncoding.DecodeString(s); err == nil && (string(echo) == "{}" || string(echo) == `{"v":2}`) {
		return Cursor{}, nil // the empty object a client may echo (it holds nothing to seal): the first page
	}
	raw, err := sealer().Open(s, adOf(bind, key))
	if err != nil {
		return Cursor{}, err
	}
	var c Cursor
	if err := json.Unmarshal(raw, &c); err != nil {
		return Cursor{}, fmt.Errorf("%w: json: %w", ErrInvalidCursor, err)
	}
	if c.V != CursorVersion {
		if c.V == 0 && c.isZero() {
			return Cursor{}, nil // "{}": the first page, as an empty cursor
		}
		return Cursor{}, fmt.Errorf("%w: version %d, want %d", ErrInvalidCursor, c.V, CursorVersion)
	}
	if c.isZero() {
		return Cursor{}, nil // {"v":2}: the first page
	}
	switch {
	case c.Key != key:
		return Cursor{}, fmt.Errorf("%w: issued for sort %q, not %q", ErrInvalidCursor, c.Key, key)
	case c.ID == "":
		return Cursor{}, fmt.Errorf("%w: a sort value without an id", ErrInvalidCursor)
	case !validID(c.ID):
		return Cursor{}, fmt.Errorf("%w: id", ErrInvalidCursor)
	case c.Text != nil && len(*c.Text) > MaxCursorText:
		return Cursor{}, fmt.Errorf("%w: text value over %d bytes", ErrInvalidCursor, MaxCursorText)
	case c.Text != nil && strings.ContainsRune(*c.Text, 0):
		return Cursor{}, fmt.Errorf("%w: text value holds the NUL character", ErrInvalidCursor) // Postgres refuses it (22021): a tampered cursor is a 400, never a 500
	}
	if err := checkValues(&c, kind, key == ""); err != nil {
		return Cursor{}, fmt.Errorf("%w: %w", ErrInvalidCursor, err)
	}
	c.Bind = bind
	return c, nil
}

// checkValues holds the value slots to the kind: exactly the slots the kind needs, or none at all on
// a null row of a nullable kind. A keyed sort's null row says so (Null), so a cursor stripped of its
// value is refused instead of jumping into the null segment; a fixed order (idAloneIsNull) keeps its
// rule that an id alone is the null row. A null row is marked Null on the way out.
func checkValues(c *Cursor, kind ValueKind, idAloneIsNull bool) error {
	hasTime, hasNum, hasText := !c.SortValue.IsZero(), c.Num != nil, c.Text != nil
	if !hasTime && !hasNum && !hasText && kind.base() != ValueNone {
		if !kind.IsNullable() || (!c.Null && !idAloneIsNull) {
			return errors.New("missing its sort value")
		}
		c.Null = true
		return nil
	}
	if c.Null {
		return errors.New("a null row with a value, or a null row of a sort that has none")
	}
	var wantTime, wantNum, wantText bool
	switch kind.base() {
	case ValueNone:
	case ValueTime:
		wantTime = true
	case ValueNum:
		wantNum = true
	case ValueText:
		wantText = true
	case ValueTimeNum:
		wantTime, wantNum = true, true
	default:
		return fmt.Errorf("unknown value kind %d", kind)
	}
	if hasTime != wantTime || hasNum != wantNum || hasText != wantText {
		return errors.New("the values do not match the sort's kind")
	}
	return nil
}

// FirstPageID is the all-FF tiebreak id (uuid.Max) used as the keyset
// bound of the first page: ordered strictly after every real UUID, so
// `(sort_value, id) < (FirstPageSortValue, FirstPageID)` matches every row.
// A string so this package stays free of project and uuid imports; callers
// that need a uuid.UUID use uuid.Max (pinned equal by a test).
const FirstPageID = "ffffffff-ffff-ffff-ffff-ffffffffffff"

// FirstPageSortValue is the first-page sentinel sort value shared by every
// keyset list: the last representable microsecond of year 9999 UTC, which
// fits PostgreSQL timestamptz and pgtype.Timestamptz bounds.
func FirstPageSortValue() time.Time {
	return time.Date(9999, 12, 31, 23, 59, 59, 999999000, time.UTC)
}

// FirstPageIDAsc is the nil UUID: the tiebreak bound of an ascending walk's first page, ordered before
// every real id, so `(sort_value, id) > (bound, FirstPageIDAsc)` matches every row.
const FirstPageIDAsc = "00000000-0000-0000-0000-000000000000"

// Sorted statements always bind a keyset bound, the first page included (the receivables canon): the
// first page is a row comparison against these bounds, never a NULL catch-all on the cursor. A null
// segment has its own statement and is never bounded by them.

// FirstPageTime is the first page's time bound: [FirstPageSortValue] for a descending walk, the zero
// time for an ascending one. The ascending bound is compared with `>=` on the non-null segment's
// first page only; it never stands for a null.
func FirstPageTime(desc bool) time.Time {
	if desc {
		return FirstPageSortValue()
	}
	return time.Time{}
}

// FirstPageNum is the first page's number bound: above every value for a descending walk, below
// every value for an ascending one.
func FirstPageNum(desc bool) int64 {
	if desc {
		return math.MaxInt64
	}
	return math.MinInt64
}

// FirstPageText is the first page's text bound: the last Unicode code point for a descending walk
// (a stored `COLLATE "C"` key sorts before it), the empty string for an ascending one.
func FirstPageText(desc bool) string {
	if desc {
		return "\U0010FFFF"
	}
	return ""
}

// Page-size policy per ADR 0038. Constants exported so per-endpoint
// handlers don't redefine them inconsistently.
const (
	DefaultPageSize = 50
	MinPageSize     = 1
	MaxPageSize     = 200
)

// ClampPageSize coerces a caller-supplied page_size into the valid
// range. Zero / negative inputs return DefaultPageSize. Values above
// MaxPageSize are capped (no error — silently clamp matches Stripe /
// GitHub UX — clients can't get a 400 from "page size too large").
func ClampPageSize(supplied int) int {
	if supplied <= 0 {
		return DefaultPageSize
	}
	if supplied > MaxPageSize {
		return MaxPageSize
	}
	if supplied < MinPageSize {
		return MinPageSize
	}
	return supplied
}

// ErrInvalidPageSize surfaces when a client supplies a page_size that is not a positive integer.
// HTTP handlers map it to 400 invalid_page_size.
var ErrInvalidPageSize = errors.New("pagination: page_size must be a positive integer")

// ParsePageSize parses the raw page_size query value once for every list endpoint: blank means "use
// the default" (0, which [ClampPageSize] turns into [DefaultPageSize]); a positive integer is passed
// on to be clamped; anything else is [ErrInvalidPageSize].
func ParsePageSize(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, ErrInvalidPageSize
	}
	return n, nil
}

// BuildPage assembles the wire response from a result slice that was
// fetched with `LIMIT page_size + 1` (the canonical "peek one extra"
// pattern from ADR 0038). The helper:
//
//   - drops the peek row if present
//   - emits has_more=true + next_cursor when the peek row existed
//   - emits has_more=false + empty next_cursor on the last page
//
// cursorFn extracts (sort_value, id) from a single item — endpoint-
// specific; usually `func(u UserDto) Cursor { return Cursor{u.JoinedAt, u.ID} }`.
//
// The slice argument may be mutated (peek row dropped); callers
// should treat it as consumed. An [Encode] error (ErrCursorTooLong) is
// handed on for the handler to log and answer 500: never a page whose
// cursor the next request would refuse.
func BuildPage[T any](items []T, pageSize int, cursorFn func(T) Cursor) (Page[T], error) { // arch-test:bare-any-generic — pure container builder.
	if pageSize <= 0 {
		pageSize = DefaultPageSize // defensive: never index items[-1] for a caller that forgot ClampPageSize
	}
	if len(items) <= pageSize {
		return Page[T]{Items: items}, nil
	}
	next, err := Encode(cursorFn(items[pageSize-1]))
	if err != nil {
		return Page[T]{}, err
	}
	return Page[T]{Items: items[:pageSize], HasMore: true, NextCursor: next}, nil
}
