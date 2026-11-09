# Contributing to `routevcr`

Thank you for your interest in contributing to `routevcr`!

## Development Prerequisites

- Go 1.25+
- No CGo or external services required — all tests run against local `net/http/httptest` upstreams.

## Local Workflow

```bash
# Run static analysis and full race-checked test suite
go vet ./...
go test -race -cover ./...

# Run micro-benchmarks
go test -bench=. -benchmem ./internal/...

# Build and run the self-contained local demo
go run ./cmd/routevcr demo
```

## Coding Standards

- **Zero-dependency core**: Keep `routevcr` stdlib-first and `CGO_ENABLED=0` compatible. Avoid adding third-party dependencies unless there is a compelling, well-discussed need.
- **Concurrency safety**: Every shared structure (EWMA metrics, circuit breakers, budget ledgers, trace ring buffers, cassette store) must pass `go test -race ./...`.
- **Protocol fidelity**: Any changes to OpenAI or Anthropic wire codecs/translators should include round-trip unit tests covering both non-streaming and SSE streaming responses (including tool calls).
- **Commit messages**: Use [Conventional Commits](https://www.conventionalcommits.org/) (`feat(router): ...`, `fix(vcr): ...`, `test: ...`, `docs: ...`).

## Submitting a Pull Request

1. Fork the repository and create a topic branch off `main`.
2. Add or update unit/integration tests covering your changes.
3. Ensure `go vet ./...` and `go test -race ./...` pass cleanly.
4. Open a pull request describing the motivation, design trade-offs, and verification output.
