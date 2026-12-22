package agents

import (
	"math"
	"strconv"
	"strings"
	"unicode"
)

// The SDK's error messages quote values the way Python's repr() does, so that Go and Python
// users read the same text. These helpers reproduce that formatting for the values the messages use.

// pyRepr formats s as Python's repr() of a str.
func pyRepr(s string) string {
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
		case r < 0x20 || r == 0x7f:
			b.WriteString(`\x`)
			b.WriteString(leftPad(strconv.FormatInt(int64(r), 16), 2))
		case !unicode.IsPrint(r):
			if r <= 0xffff {
				b.WriteString(`\u`)
				b.WriteString(leftPad(strconv.FormatInt(int64(r), 16), 4))
			} else {
				b.WriteString(`\U`)
				b.WriteString(leftPad(strconv.FormatInt(int64(r), 16), 8))
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

func leftPad(s string, width int) string {
	if len(s) >= width {
		return s
	}
	return strings.Repeat("0", width-len(s)) + s
}

// pyOptionalRepr formats a string pointer as Python's repr() of str | None.
func pyOptionalRepr(s *string) string {
	if s == nil {
		return "None"
	}
	return pyRepr(*s)
}

// pyListRepr formats values as Python's repr() of a list of str.
func pyListRepr(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = pyRepr(value)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// pyJoinRepr joins the repr() of each value with sep, as Python's `sep.join(map(repr, values))`.
func pyJoinRepr(values []string, sep string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = pyRepr(value)
	}
	return strings.Join(quoted, sep)
}

// pyFloatRepr formats f as Python's repr() of a float.
func pyFloatRepr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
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

// pyFormatG formats f as Python's `format(f, "g")`.
func pyFormatG(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	return strconv.FormatFloat(f, 'g', 6, 64)
}

// isProgrammaticIdentifier reports whether value is an ASCII identifier that may also hold `$`,
// as the model's programs name tools.
func isProgrammaticIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for i, r := range value {
		letter := r < 0x80 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
		digit := r >= '0' && r <= '9'
		if r == '_' || r == '$' || letter || (digit && i > 0) {
			continue
		}
		return false
	}
	return true
}
