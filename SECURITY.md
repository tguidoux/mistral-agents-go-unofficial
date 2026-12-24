# Security policy

## Reporting a vulnerability

Report vulnerabilities privately through GitHub's
[private vulnerability reporting](https://github.com/tguidoux/mistral-agents-go-unofficial/security/advisories/new)
(**Security** tab → **Report a vulnerability**). Do not open a public issue, and never include a real API key or
other secret in a report.

Include the affected version (`agents.Version` or the tag), what an attacker can do, and the smallest steps or code
that reproduce it. You get an acknowledgement within a few days; a fix is released as a new version, never by
moving an existing tag, and the advisory is published once the fix is out.

This is an unofficial Go port. A vulnerability in Mistral's services or in the Python `mistralai-agents` package
itself is Mistral's to handle: report it to Mistral.

## Supported versions

Only the latest release receives security fixes. Each release is built with the Go toolchain pinned in `go.mod`,
and CI runs `govulncheck` on every change.
