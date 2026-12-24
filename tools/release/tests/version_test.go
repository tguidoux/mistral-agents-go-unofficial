package tests

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/tools/release"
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

func TestGoTagRejectsPostAndDevReleasesExplicitly(t *testing.T) {
	for _, v := range []string{"1.2.1.post1", "1.2.1.dev3", "1.3.0rc1.dev2", "1.2.1post2"} {
		_, err := release.GoTag(v)
		assert.ErrorIs(t, err, release.ErrUnmappable, v)
	}
	_, err := release.GoTag("1.2")
	require.Error(t, err)
	assert.NotErrorIs(t, err, release.ErrUnmappable)
}

func TestNewestFollowsPEP440Order(t *testing.T) {
	versions := []string{"1.1.0rc9", "1.2.0", "1.10.0a1", "1.2.1", "1.10.0b2", "1.9.9", "1.10.0rc1", "1.2.1.post1", "2.0.0.dev1"}
	assert.Equal(t, "1.10.0rc1", release.Newest(versions))
	assert.Equal(t, "1.2.1", release.Newest([]string{"1.2.1", "1.2.1rc3", "1.2.0"}))
	assert.Equal(t, "1.1.0rc10", release.Newest([]string{"1.1.0rc9", "1.1.0rc10"}))
	assert.Empty(t, release.Newest([]string{"1.2.1.post1"}))
}

func TestIsNewerNeverProposesAnOlderVersion(t *testing.T) {
	cases := []struct {
		candidate, current string
		newer              bool
	}{
		{"1.2.2", "1.2.1", true},
		{"1.3.0rc1", "1.2.1", true},
		{"1.2.1", "1.3.0rc1", false},
		{"1.3.0", "1.3.0rc1", true},
		{"1.3.0rc2", "1.3.0rc1", true},
		{"1.2.1", "1.2.1", false},
		{"1.2.0", "1.2.1", false},
	}
	for _, c := range cases {
		got, err := release.IsNewer(c.candidate, c.current)
		require.NoError(t, err)
		assert.Equal(t, c.newer, got, "%s > %s", c.candidate, c.current)
	}
	_, err := release.IsNewer("1.2.1.post1", "1.2.1")
	assert.ErrorIs(t, err, release.ErrUnmappable)
}

func TestCheckTagIsNewRefusesAnExistingTag(t *testing.T) {
	fake := func(local, remote string) release.Git {
		return func(args ...string) (string, error) {
			if args[0] == "tag" {
				return local, nil
			}
			return remote, nil
		}
	}
	assert.NoError(t, release.CheckTagIsNew("v1.2.2", fake("", "")))
	assert.ErrorContains(t, release.CheckTagIsNew("v1.2.1", fake("v1.2.1\n", "")), "exists locally")
	assert.ErrorContains(t, release.CheckTagIsNew("v1.2.1", fake("", "8c8395a\trefs/tags/v1.2.1\n")), "exists on origin")
}
