package tests

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

func TestVersionMirrorsPyPI(t *testing.T) {
	assert.Regexp(t, `^\d+\.\d+\.\d+`, agents.Version)
}
