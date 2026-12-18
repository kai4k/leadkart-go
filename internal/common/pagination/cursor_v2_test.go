package pagination_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

const cursorID = "019234ab-cd56-7890-abcd-ef0123456789"

func ptr[T any](v T) *T { return &v } // arch-test:bare-any-generic — a test literal helper.

// rawToken forges a well-sealed cursor around raw JSON, under the sort the JSON names (as Encode does), so a
// test reaches the shape checks past the seal.
func rawToken(raw string) string {
	var k struct {
		Key string `json:"k"`
	}
	if err := json.Unmarshal([]byte(raw), &k); err != nil {
		panic(err) // a test forging a cursor passes JSON
	}
	return pagination.SealForTest(raw, k.Key)
}

// plainToken is an unsealed cursor, the form every cursor had before they were sealed.
func plainToken(raw string) string { return base64.RawURLEncoding.EncodeToString([]byte(raw)) }

// Every cursor Go issues names its version, so a cursor from before the deploy is told apart.
func TestEncode_WritesVersionTwo(t *testing.T) {
	t.Parallel()
	token := encode(t, pagination.Cursor{Key: "name:asc", Text: ptr("asha"), ID: cursorID})
	raw, err := pagination.OpenForTest(token, "name:asc")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("json: %v", err)
	}
	if m["v"] != float64(2) || pagination.CursorVersion != 2 {
		t.Fatalf("token %s: v = %v, want 2", raw, m["v"])
	}
	if encode(t, pagination.Cursor{}) != "" {
		t.Fatal("the zero cursor must still encode as the empty string")
	}
}

func TestDecodeFor_RoundTripsEachKind(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		kind pagination.ValueKind
		c    pagination.Cursor
	}{
		"time":     {pagination.ValueTime, pagination.Cursor{Key: "created:desc", SortValue: at, ID: cursorID}},
		"num":      {pagination.ValueNum, pagination.Cursor{Key: "amount:desc", Num: ptr(int64(-125_00)), ID: cursorID}},
		"text":     {pagination.ValueText, pagination.Cursor{Key: "name:asc", Text: ptr("asha medicos"), ID: cursorID}},
		"time+num": {pagination.ValueTimeNum, pagination.Cursor{Key: "temperature:desc", Num: ptr(int64(3)), SortValue: at, ID: cursorID}},
		"id only":  {pagination.ValueNone, pagination.Cursor{Key: "id:asc", ID: cursorID}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := pagination.DecodeFor(encode(t, tc.c), pagination.TestBinding, tc.c.Key, tc.kind)
			if err != nil {
				t.Fatalf("DecodeFor: %v", err)
			}
			want := tc.c
			want.V = pagination.CursorVersion
			if !cursorsEqual(got, want) {
				t.Fatalf("round trip = %+v, want %+v", got, want)
			}
		})
	}
}

// A nullable sort walks its null rows as a second segment: the cursor on a null row carries the
// flag and the id alone. Only a kind declared nullable accepts it.
func TestDecodeFor_RoundTripsANullRow(t *testing.T) {
	t.Parallel()
	c := pagination.Cursor{Key: "last_contacted:asc", Null: true, ID: cursorID}
	token := encode(t, c)
	got, err := pagination.DecodeFor(token, pagination.TestBinding, c.Key, pagination.ValueTime.Nullable())
	if err != nil {
		t.Fatalf("DecodeFor nullable: %v", err)
	}
	if !got.Null || got.ID != cursorID || !got.SortValue.IsZero() || got.Num != nil || got.Text != nil {
		t.Fatalf("null row = %+v", got)
	}
	if _, err := pagination.DecodeFor(token, pagination.TestBinding, c.Key, pagination.ValueTime); !errors.Is(err, pagination.ErrInvalidCursor) {
		t.Fatalf("a null row under a non-nullable kind: %v, want ErrInvalidCursor", err)
	}
	if !pagination.ValueNum.Nullable().IsNullable() || pagination.ValueNum.IsNullable() {
		t.Fatal("Nullable marks the kind, and only the marked kind")
	}
	// A nullable kind still takes a cursor on a row that has a value.
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	valued := pagination.Cursor{Key: c.Key, SortValue: at, ID: cursorID}
	if got, err := pagination.DecodeFor(encode(t, valued), pagination.TestBinding, c.Key, pagination.ValueTime.Nullable()); err != nil || got.Null || !got.SortValue.Equal(at) {
		t.Fatalf("a valued row under a nullable kind: %+v, %v", got, err)
	}
}

func TestDecodeFor_EmptyIsTheFirstPage(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", plainToken(`{}`), plainToken(`{"v":2}`)} {
		got, err := pagination.DecodeFor(raw, pagination.TestBinding, "name:asc", pagination.ValueText)
		if err != nil || !cursorsEqual(got, pagination.Cursor{}) {
			t.Fatalf("DecodeFor(%q) = %+v, %v; want the zero cursor", raw, got, err)
		}
	}
}

func TestDecodeFor_RefusesAnotherSortsCursor(t *testing.T) {
	t.Parallel()
	token := encode(t, pagination.Cursor{Key: "name:asc", Text: ptr("asha"), ID: cursorID})
	for _, key := range []string{"name:desc", "created:desc", ""} {
		if _, err := pagination.DecodeFor(token, pagination.TestBinding, key, pagination.ValueText); !errors.Is(err, pagination.ErrInvalidCursor) {
			t.Errorf("a name:asc cursor decoded for %q: %v, want ErrInvalidCursor", key, err)
		}
	}
	// A keyed cursor is not a fixed-order list's cursor either.
	if _, err := pagination.Decode(token, pagination.TestBinding); !errors.Is(err, pagination.ErrInvalidCursor) {
		t.Errorf("Decode of a keyed cursor: %v, want ErrInvalidCursor", err)
	}
}

func TestDecodeFor_RefusesAVersionOneCursor(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"v1, no version": `{"s":"2026-05-18T12:34:56Z","i":"` + cursorID + `"}`,
		"v1, id alone":   `{"i":"` + cursorID + `"}`,
		"version 1":      `{"v":1,"s":"2026-05-18T12:34:56Z","i":"` + cursorID + `"}`,
		"version 3":      `{"v":3,"s":"2026-05-18T12:34:56Z","i":"` + cursorID + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := pagination.DecodeFor(rawToken(raw), pagination.TestBinding, "", pagination.ValueTime.Nullable()); !errors.Is(err, pagination.ErrInvalidCursor) {
				t.Fatalf("DecodeFor: %v, want ErrInvalidCursor", err)
			}
			if _, err := pagination.Decode(rawToken(raw), pagination.TestBinding); !errors.Is(err, pagination.ErrInvalidCursor) {
				t.Fatalf("Decode: %v, want ErrInvalidCursor", err)
			}
		})
	}
}

func TestDecodeFor_RefusesMissingOrForeignValue(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		kind pagination.ValueKind
		c    pagination.Cursor
	}{
		"num sort, no n":                {pagination.ValueNum, pagination.Cursor{Key: "k:asc", ID: cursorID}},
		"num sort holding a time":       {pagination.ValueNum, pagination.Cursor{Key: "k:asc", Num: ptr(int64(1)), SortValue: at, ID: cursorID}},
		"text sort holding n":           {pagination.ValueText, pagination.Cursor{Key: "k:asc", Num: ptr(int64(1)), ID: cursorID}},
		"text sort holding n and t":     {pagination.ValueText, pagination.Cursor{Key: "k:asc", Num: ptr(int64(1)), Text: ptr("a"), ID: cursorID}},
		"time sort, no s":               {pagination.ValueTime, pagination.Cursor{Key: "k:asc", ID: cursorID}},
		"time sort holding t":           {pagination.ValueTime, pagination.Cursor{Key: "k:asc", SortValue: at, Text: ptr("a"), ID: cursorID}},
		"time+num missing the num":      {pagination.ValueTimeNum, pagination.Cursor{Key: "k:asc", SortValue: at, ID: cursorID}},
		"time+num missing the time":     {pagination.ValueTimeNum, pagination.Cursor{Key: "k:asc", Num: ptr(int64(2)), ID: cursorID}},
		"id-only sort holding a value":  {pagination.ValueNone, pagination.Cursor{Key: "k:asc", Num: ptr(int64(2)), ID: cursorID}},
		"z cursor holding a time":       {pagination.ValueTime.Nullable(), pagination.Cursor{Key: "k:asc", Null: true, SortValue: at, ID: cursorID}},
		"z cursor holding a num":        {pagination.ValueNum.Nullable(), pagination.Cursor{Key: "k:asc", Null: true, Num: ptr(int64(0)), ID: cursorID}},
		"z cursor holding a text":       {pagination.ValueText.Nullable(), pagination.Cursor{Key: "k:asc", Null: true, Text: ptr(""), ID: cursorID}},
		"nullable num, no n and no z":   {pagination.ValueNum.Nullable(), pagination.Cursor{Key: "k:asc", ID: cursorID}},
		"z cursor under an id-only key": {pagination.ValueNone, pagination.Cursor{Key: "k:asc", Null: true, ID: cursorID}},
		"value without an id":           {pagination.ValueNum, pagination.Cursor{Key: "k:asc", Num: ptr(int64(1))}},
		"id not a uuid":                 {pagination.ValueNum, pagination.Cursor{Key: "k:asc", Num: ptr(int64(1)), ID: "42"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := pagination.DecodeFor(encode(t, tc.c), pagination.TestBinding, tc.c.Key, tc.kind); !errors.Is(err, pagination.ErrInvalidCursor) {
				t.Fatalf("DecodeFor: %v, want ErrInvalidCursor", err)
			}
		})
	}
	// A value of the wrong JSON type is refused too, never a panic further down.
	for _, raw := range []string{
		`{"v":2,"k":"k:asc","n":"12","i":"` + cursorID + `"}`,
		`{"v":2,"k":"k:asc","t":12,"i":"` + cursorID + `"}`,
	} {
		if _, err := pagination.DecodeFor(rawToken(raw), pagination.TestBinding, "k:asc", pagination.ValueNum); !errors.Is(err, pagination.ErrInvalidCursor) {
			t.Fatalf("DecodeFor(%s): %v, want ErrInvalidCursor", raw, err)
		}
	}
	// Exactly MaxCursorText bytes is the cap, and is taken; one byte more (a token Encode would never
	// mint, so a client built it) is refused.
	ok := pagination.Cursor{Key: "k:asc", Text: ptr(strings.Repeat("a", pagination.MaxCursorText)), ID: cursorID}
	if _, err := pagination.DecodeFor(encode(t, ok), pagination.TestBinding, ok.Key, pagination.ValueText); err != nil {
		t.Fatalf("a text at the cap: %v", err)
	}
	over := `{"v":2,"k":"k:asc","t":"` + strings.Repeat("a", pagination.MaxCursorText+1) + `","i":"` + cursorID + `"}`
	if _, err := pagination.DecodeFor(rawToken(over), pagination.TestBinding, "k:asc", pagination.ValueText); !errors.Is(err, pagination.ErrInvalidCursor) {
		t.Fatalf("a text over the cap: %v, want ErrInvalidCursor", err)
	}
}

// The fixed-order lists keep their rule: on a nullable time order (a product's batches, no expiry)
// a cursor of an id alone is the null segment.
func TestDecode_KeepsTheNullableTimeRule(t *testing.T) {
	t.Parallel()
	got, err := pagination.Decode(encode(t, pagination.Cursor{ID: cursorID}), pagination.TestBinding)
	if err != nil || got.ID != cursorID || !got.SortValue.IsZero() || !got.Null {
		t.Fatalf("an id alone: %+v, %v; want the null segment", got, err)
	}
	at := time.Date(2026, 5, 18, 12, 34, 56, 0, time.UTC)
	got, err = pagination.Decode(encode(t, pagination.Cursor{SortValue: at, ID: cursorID}), pagination.TestBinding)
	if err != nil || got.Null || !got.SortValue.Equal(at) {
		t.Fatalf("a dated row: %+v, %v", got, err)
	}
	if _, err := pagination.DecodeSequence(rawToken(`{"s":"2026-05-18T12:34:56Z","i":"12"}`), pagination.TestBinding); !errors.Is(err, pagination.ErrInvalidCursor) {
		t.Fatalf("DecodeSequence of a version-one cursor: %v, want ErrInvalidCursor", err)
	}
}

func TestFirstPageBounds(t *testing.T) {
	t.Parallel()
	if pagination.FirstPageNum(true) != math.MaxInt64 || pagination.FirstPageNum(false) != math.MinInt64 {
		t.Error("FirstPageNum: desc starts above every value, asc below")
	}
	if pagination.FirstPageText(true) != "\U0010FFFF" || pagination.FirstPageText(false) != "" {
		t.Error("FirstPageText: desc starts at the last code point, asc at the empty string")
	}
	if !pagination.FirstPageTime(true).Equal(pagination.FirstPageSortValue()) || !pagination.FirstPageTime(false).IsZero() {
		t.Error("FirstPageTime: desc is FirstPageSortValue, asc the zero time")
	}
	if pagination.FirstPageIDAsc != "00000000-0000-0000-0000-000000000000" {
		t.Error("FirstPageIDAsc is the nil UUID")
	}
}

func cursorsEqual(a, b pagination.Cursor) bool {
	eqNum := (a.Num == nil) == (b.Num == nil) && (a.Num == nil || *a.Num == *b.Num)
	eqText := (a.Text == nil) == (b.Text == nil) && (a.Text == nil || *a.Text == *b.Text)
	return a.V == b.V && a.Key == b.Key && a.SortValue.Equal(b.SortValue) && eqNum && eqText && a.Null == b.Null && a.ID == b.ID
}

// Review I-3: the longest stored text key is a lead's contact name, 200 characters (CHECK
// length(contact_name) BETWEEN 2 AND 200), lower-cased into contact_name_key. In Devanagari that is
// 600 bytes; a page ending on such a lead must hand on a cursor the next request takes, or every row
// after it is unreachable.
func TestDecodeFor_RoundTripsTheLongestMultiByteKey(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("आ", 200)
	if len(name) != 600 {
		t.Fatalf("fixture: %d bytes", len(name))
	}
	c := pagination.Cursor{Key: "name:asc", Text: &name, ID: cursorID}
	got, err := pagination.DecodeFor(encode(t, c), pagination.TestBinding, c.Key, pagination.ValueText)
	if err != nil || got.Text == nil || *got.Text != name {
		t.Fatalf("a 200-character Devanagari key: %v", err)
	}
	// Four bytes a character, the widest UTF-8, still fits: 200 × 4 = 800 bytes.
	wide := strings.Repeat("𑀅", 200)
	if _, err := pagination.DecodeFor(encode(t, pagination.Cursor{Key: "name:asc", Text: &wide, ID: cursorID}), pagination.TestBinding, "name:asc", pagination.ValueText); err != nil {
		t.Fatalf("a 200-character key of 4-byte characters (%d bytes): %v", len(wide), err)
	}
}

// Re-review N-4: Encode never mints a cursor DecodeFor would refuse. One constant caps both: a text
// of exactly MaxCursorText bytes encodes and decodes; one byte more is ErrCursorTooLong at Encode
// (a server fault, never the client's 400 invalid_cursor), and BuildPage hands it on.
func TestEncode_RefusesATextOverTheCap(t *testing.T) {
	t.Parallel()
	at := pagination.Cursor{Key: "k:asc", Text: ptr(strings.Repeat("a", pagination.MaxCursorText)), ID: cursorID}
	token, err := pagination.Encode(at, pagination.TestBinding)
	if err != nil {
		t.Fatalf("Encode at the cap: %v", err)
	}
	if _, err := pagination.DecodeFor(token, pagination.TestBinding, at.Key, pagination.ValueText); err != nil {
		t.Fatalf("DecodeFor at the cap: %v", err)
	}
	over := pagination.Cursor{Key: "k:asc", Text: ptr(strings.Repeat("a", pagination.MaxCursorText+1)), ID: cursorID}
	token, err = pagination.Encode(over, pagination.TestBinding)
	if !errors.Is(err, pagination.ErrCursorTooLong) || errors.Is(err, pagination.ErrInvalidCursor) || token != "" {
		t.Fatalf("Encode over the cap = %q, %v; want ErrCursorTooLong (not ErrInvalidCursor), no token", token, err)
	}
	rows := []string{"a", "b"}
	if _, err := pagination.BuildPage(rows, 1, pagination.TestBinding, func(string) pagination.Cursor { return over }); !errors.Is(err, pagination.ErrCursorTooLong) {
		t.Fatalf("BuildPage: %v, want ErrCursorTooLong", err)
	}
	if page, err := pagination.BuildPage(rows, 2, pagination.TestBinding, func(string) pagination.Cursor { return over }); err != nil || page.HasMore {
		t.Fatalf("a last page mints no cursor: %+v, %v", page, err)
	}
}

// encode is Encode for a cursor the test builds within the cap.
func encode(t testing.TB, c pagination.Cursor) string {
	t.Helper()
	token, err := pagination.Encode(c, pagination.TestBinding)
	if err != nil {
		t.Fatalf("Encode(%+v): %v", c, err)
	}
	return token
}

// buildPage is BuildPage for items whose cursors are within the cap.
func buildPage[T any](t testing.TB, items []T, size int, cursorFn func(T) pagination.Cursor) pagination.Page[T] { // arch-test:bare-any-generic — a test helper over any item.
	t.Helper()
	page, err := pagination.BuildPage(items, size, pagination.TestBinding, cursorFn)
	if err != nil {
		t.Fatalf("BuildPage: %v", err)
	}
	return page
}

// A text key holding the NUL character is a tampered cursor: Postgres refuses it (SQLSTATE 22021), so the decode
// refuses it first, as an invalid cursor (a 400), never a 500 from the read.
func TestDecodeFor_RefusesATextKeyWithNUL(t *testing.T) {
	t.Parallel()
	token := rawToken(`{"v":2,"k":"name:asc","t":"ab\u0000cd","i":"` + cursorID + `"}`)
	if _, err := pagination.DecodeFor(token, pagination.TestBinding, "name:asc", pagination.ValueText); !errors.Is(err, pagination.ErrInvalidCursor) {
		t.Fatalf("a NUL in the text key: %v, want ErrInvalidCursor", err)
	}
}
