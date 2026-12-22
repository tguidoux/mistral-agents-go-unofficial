package tests

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tguidoux/mistralai-agents-go/agents"
)

func TestVersionMirrorsPyPI(t *testing.T) {
	assert.Regexp(t, `^\d+\.\d+\.\d+`, agents.Version)
}
