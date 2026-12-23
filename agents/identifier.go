package agents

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
