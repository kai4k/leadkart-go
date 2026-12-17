package identitytest

import (
	"encoding"
	"fmt"
	"strings"
)

// RedactionProblems lists how v, a value holding a secret, fails to redact in every printer (none: it redacts):
// it must implement String, GoString, Format and MarshalText, and none of %v, %+v, %#v, %s, String,
// GoString or MarshalText may print any of leaks (review sec1 I-6, round 2 item 11). name must appear
// in each, so the line still says what it was.
func RedactionProblems(v any, name string, leaks ...string) []string {
	tm, ok := v.(encoding.TextMarshaler)
	if !ok {
		return append(printerProblems(v, name, leaks, nil), fmt.Sprintf("%T has no MarshalText: a JSON log line prints its fields", v))
	}
	text, err := tm.MarshalText()
	if err != nil {
		return append(printerProblems(v, name, leaks, nil), fmt.Sprintf("%T.MarshalText: %v", v, err))
	}
	return printerProblems(v, name, leaks, map[string]string{"MarshalText": string(text)})
}

// WireRedactionProblems is [RedactionProblems] for a wire body: its JSON is the answer the owner reads, so it keeps its
// encoding (no MarshalText: encoding/json would send the redacted line), but no fmt printer shows what
// it carries.
func WireRedactionProblems(v any, name string, leaks ...string) []string {
	out := printerProblems(v, name, leaks, nil)
	if _, ok := v.(encoding.TextMarshaler); ok {
		out = append(out, fmt.Sprintf("%T has a MarshalText: its JSON body would carry the redacted line, not the answer", v))
	}
	return out
}

func printerProblems(v any, name string, leaks []string, more map[string]string) []string {
	var out []string
	outs := map[string]string{"%v": fmt.Sprintf("%v", v), "%+v": fmt.Sprintf("%+v", v), "%#v": fmt.Sprintf("%#v", v), "%s": fmt.Sprintf("%s", v)}
	if s, ok := v.(fmt.Stringer); ok {
		outs["String"] = s.String()
	} else {
		out = append(out, fmt.Sprintf("%T has no String", v))
	}
	if s, ok := v.(fmt.GoStringer); ok {
		outs["GoString"] = s.GoString()
	} else {
		out = append(out, fmt.Sprintf("%T has no GoString", v))
	}
	if _, ok := v.(fmt.Formatter); !ok {
		out = append(out, fmt.Sprintf("%T has no Format: %%x and the other verbs print its fields", v))
	}
	for k, s := range more {
		outs[k] = s
	}
	for printer, s := range outs {
		for _, leak := range leaks {
			if leak != "" && strings.Contains(s, leak) {
				out = append(out, fmt.Sprintf("%T under %s prints %q: %s", v, printer, leak, s))
			}
		}
		if !strings.Contains(s, name) {
			out = append(out, fmt.Sprintf("%T under %s does not name it (%q): %s", v, printer, name, s))
		}
	}
	return out
}
