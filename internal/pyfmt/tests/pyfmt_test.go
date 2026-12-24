package tests

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// The expected values are the output of `python3 -c "print(repr(value))"`.
func TestReprMatchesPython(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "''"},
		{"abc", "'abc'"},
		{"it's", `"it's"`},
		{`say "hi"`, `'say "hi"'`},
		{`both ' and "`, `'both \' and "'`},
		{`a\b`, `'a\\b'`},
		{"l1\nl2\tt\rr", `'l1\nl2\tt\rr'`},
		{"\x00\x07\x1b\x7f", `'\x00\x07\x1b\x7f'`},
		{"\u00a0", `'\xa0'`},
		{"été", "'été'"},
		{"\u2003", `'\u2003'`},
		{"\u200b", `'\u200b'`},
		{"😀", "'😀'"},
		{"\U000E0001", `'\U000e0001'`},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, pyfmt.Repr(c.in), "repr of %q", c.in)
	}
}

func TestCollectionReprs(t *testing.T) {
	value := "x"
	assert.Equal(t, "None", pyfmt.OptionalRepr(nil))
	assert.Equal(t, "'x'", pyfmt.OptionalRepr(&value))
	assert.Equal(t, `['a', "b'"]`, pyfmt.ListRepr([]string{"a", "b'"}))
	assert.Equal(t, "[]", pyfmt.ListRepr(nil))
	assert.Equal(t, "'a' or 'b'", pyfmt.JoinRepr([]string{"a", "b"}, " or "))
}

// The expected values are Python's repr(f) and format(f, "g").
func TestFloatFormatsMatchPython(t *testing.T) {
	cases := []struct {
		in         float64
		repr, fmtG string
	}{
		{0.1, "0.1", "0.1"},
		{1, "1.0", "1"},
		{1e16, "1e+16", "1e+16"},
		{1.5e-5, "1.5e-05", "1.5e-05"},
		{0.0001, "0.0001", "0.0001"},
		{123456789, "123456789.0", "1.23457e+08"},
		{-2.5, "-2.5", "-2.5"},
		{math.Inf(-1), "-inf", "-inf"},
		{math.NaN(), "nan", "nan"},
	}
	for _, c := range cases {
		assert.Equal(t, c.repr, pyfmt.FloatRepr(c.in), "repr of %v", c.in)
		assert.Equal(t, c.fmtG, pyfmt.FormatG(c.in), "format g of %v", c.in)
	}
}
