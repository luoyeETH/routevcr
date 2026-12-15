# Security Policy

## Supported Versions

| Version | Supported |
| ------- | --------- |
| 0.3.x   | Yes       |
| < 0.3   | No        |

## Reporting a Vulnerability

If you discover a security vulnerability in `routevcr` (for example, credential leakage into recorded VCR cassettes, budget-breaker bypasses, request smuggling, or path traversal in the cassette store), please do **not** open a public GitHub issue.

Instead, email **dev@luoye.de** with:

- A concise description of the issue and affected component(s).
- Steps to reproduce or a minimal Go test / `curl` proof of concept.
- Potential impact and suggested remediation, if known.

You can expect an acknowledgment within 48 hours and a coordinated fix timeline once confirmed.

## Security Design Notes

- **Secret Redaction**: By default, `routevcr` strips `Authorization`, `X-Api-Key`, `Cookie`, and `Proxy-Authorization` headers before hashing or persisting VCR cassettes.
- **Zero CGo & Minimal Attack Surface**: `routevcr` builds with pure Go standard library packages (`CGO_ENABLED=0`) and embeds its read-only inspector UI with zero third-party browser dependencies.
- **Cassette Key Containment**: Cassette lookup keys are strictly validated as hex digests before resolving filesystem paths to prevent directory traversal.
