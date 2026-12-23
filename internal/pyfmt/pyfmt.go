// Package pyfmt formats values the way Python's repr() and format() do.
//
// The SDK's error messages quote values as the Python SDK does, so that Go and Python users read the
// same text. Every package that quotes a value in a message uses these helpers.
package pyfmt

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

// Repr formats s as Python's repr() of a str: single quotes, or double quotes when s contains a
// single quote and no double quote; backslash escapes for \\, \n, \r, \t, the active quote and
// non-printable characters (\xNN, \uNNNN, \UNNNNNNNN).
func Repr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r >= 0x7f && r <= 0xff && !unicode.IsPrint(r):
			fmt.Fprintf(&b, `\x%02x`, r)
		case !unicode.IsPrint(r):
			if r <= 0xffff {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				fmt.Fprintf(&b, `\U%08x`, r)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// OptionalRepr formats a string pointer as Python's repr() of str | None.
func OptionalRepr(s *string) string {
	if s == nil {
		return "None"
	}
	return Repr(*s)
}

// ListRepr formats values as Python's repr() of a list of str.
func ListRepr(values []string) string {
	return "[" + JoinRepr(values, ", ") + "]"
}

// JoinRepr joins the repr() of each value with sep, as Python's `sep.join(map(repr, values))`.
func JoinRepr(values []string, sep string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = Repr(value)
	}
	return strings.Join(quoted, sep)
}

// FloatRepr formats f as Python's repr() of a float.
func FloatRepr(f float64) string {
	if special, ok := specialFloat(f); ok {
		return special
	}
	scientific := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, exponentText, _ := strings.Cut(scientific, "e")
	exponent, _ := strconv.Atoi(exponentText)
	if exponent < -4 || exponent >= 16 {
		return mantissa + "e" + exponentText[:1] + leftPad(exponentText[1:], 2)
	}
	text := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

// FormatG formats f as Python's `format(f, "g")`.
func FormatG(f float64) string {
	if special, ok := specialFloat(f); ok {
		return special
	}
	return strconv.FormatFloat(f, 'g', 6, 64)
}

func specialFloat(f float64) (string, bool) {
	switch {
	case math.IsNaN(f):
		return "nan", true
	case math.IsInf(f, 1):
		return "inf", true
	case math.IsInf(f, -1):
		return "-inf", true
	}
	return "", false
}

func leftPad(s string, width int) string {
	if len(s) >= width {
		return s
	}
	return strings.Repeat("0", width-len(s)) + s
}
