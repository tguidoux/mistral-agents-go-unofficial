package sessionworkflow

import (
	"crypto/sha256"
	"encoding/hex"
)

// sha256Sum is the hex SHA-256 of value.
func sha256Sum(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
