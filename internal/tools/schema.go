package tools

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Field defines the closed, flat, string-only schema accepted from a caller.
// Domain-specific checks (dates, IDs, enum values) still belong to the tool.
type Field struct {
	MaxRunes int
	Optional bool
}

type Arguments map[string]string

func parseArguments(raw []byte, schema map[string]Field) (Arguments, bool) {
	if len(raw) > 4096 || !utf8.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, err := d.Token(); err != nil || first != json.Delim('{') {
		return nil, false
	}
	values := Arguments{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		field, known := schema[key]
		_, repeated := values[key]
		if err != nil || !ok || !known || repeated {
			return nil, false
		}
		var v *string
		if d.Decode(&v) != nil || v == nil || strings.ContainsFunc(*v, func(r rune) bool {
			return unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp)
		}) {
			return nil, false
		}
		value := strings.TrimSpace(*v)
		if (!field.Optional && value == "") || utf8.RuneCountInString(value) > field.MaxRunes {
			return nil, false
		}
		values[key] = value
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	for key, field := range schema {
		if !field.Optional && values[key] == "" {
			return nil, false
		}
	}
	return values, true
}
