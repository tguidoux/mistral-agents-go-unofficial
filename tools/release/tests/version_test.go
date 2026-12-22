package tests

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/tools/release"
)

func TestGoTagRoundTrip(t *testing.T) {
	cases := map[string]string{
		"1.2.1":     "v1.2.1",
		"1.2.0rc11": "v1.2.0-rc.11",
		"2.0.0a1":   "v2.0.0-alpha.1",
		"2.0.0b2":   "v2.0.0-beta.2",
	}
	for pypi, tag := range cases {
		got, err := release.GoTag(pypi)
		require.NoError(t, err)
		assert.Equal(t, tag, got)
		back, err := release.PyPIVersion(tag)
		require.NoError(t, err)
		assert.Equal(t, pypi, back)
	}
}

func TestGoTagRejectsUnknownVersions(t *testing.T) {
	_, err := release.GoTag("1.2.post1")
	assert.Error(t, err)
	_, err = release.PyPIVersion("1.2.1")
	assert.Error(t, err)
}

func TestNotesExtractsOneSection(t *testing.T) {
	changelog := "# Changelog\n\n## [1.2.1] - 2026-12-09\n\n### Fixed\n\n- a\n\n## [1.2.0] - 2026-12-04\n\n- b\n"
	notes, err := release.Notes(changelog, "1.2.1")
	require.NoError(t, err)
	assert.Equal(t, "### Fixed\n\n- a\n", notes)
	_, err = release.Notes(changelog, "9.9.9")
	assert.Error(t, err)
}
