# Changelog

All notable changes to `routevcr` will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.3.4] - 2026-12-15

### Added
- End-to-end gateway integration test suite covering protocol translation, upstream failover, VCR byte-determinism, and concurrent `-race` safety.
- Performance benchmark suite covering proxy overhead, OpenAI ↔ Anthropic translation, atomic budget reservation/reconciliation, and offline SSE cassette replay.
- Multi-stage `scratch` `Dockerfile` (~9 MB total image with CA certificates), runnable `examples/` (`routevcr.yaml`, `ci-vcr-replay.yaml`, `run-demo.sh`), and GitHub Actions CI workflow.
- Architecture diagram, captured self-contained demo transcript, response/control headers table, and benchmark measurements in `README.md`.

### Changed
- Updated CLI default version, OTLP instrumentation scope version, `Dockerfile` build arg, and supported security policy range to `0.3.4`.

## [0.3.0] - 2026-12-05

### Added
- **Observability & Telemetry (`internal/telemetry`)**: Prometheus `/metrics` exposition, OTLP/JSON (`gen_ai.*`) span exporter (file and HTTP), and bounded in-memory trace ring buffer.
- **Embedded Offline Inspector UI (`internal/ui`)**: Dark-mode `/ui` trace, budget, provider health, and cassette inspector SPA embedded via `go:embed` with zero CDN dependencies.
- **HTTP Gateway (`internal/server`)**: Unified `/v1/chat/completions` and `/v1/messages` server wiring protocol translation, failover, atomic budget guard, fault injection, and VCR middleware.
- **CLI & Self-Contained Demo (`cmd/routevcr`, `internal/demo`)**: `serve`, `check-config`, `cassettes list|inspect`, `demo`, and `version` subcommands.

## [0.2.0] - 2026-11-24

### Added
- **Atomic Token & USD Budget Circuit Breaker (`internal/budget`)**: Lock-free integer nanodollar CAS reservations, per-virtual-key & per-session hard caps (`429` JSON + `X-RouteVCR-Budget-Remaining`), built-in model pricing table, and rolling-window RPM/TPM rate limits.
- **Deterministic VCR Cassette Store (`internal/vcr`)**: Secret-redacting SHA-256 request canonicalizer and human-readable JSON/JSONL cassettes capturing exact SSE frames and inter-chunk timing deltas.
- **Offline SSE Replay Engine & Fault Injector (`internal/vcr`)**: Instant CI cassette replay and deterministic fault injection (`429`, `500`, `503`, `truncated-stream`, `latency-spike`).

## [0.1.0] - 2026-11-17

### Added
- **Zero-dependency Go 1.25 Foundation (`internal/config`)**: Pure standard-library static binary setup (`CGO_ENABLED=0`) with built-in YAML/JSON config loader, validator, and `${ENV:-default}` expansion.
- **Bidirectional OpenAI ↔ Anthropic Protocol Translators (`internal/protocol`)**: Wire types, unbounded `bufio.Reader` SSE codecs, and bidirectional JSON/SSE request & response translators supporting multi-turn `tool_calls` / `tool_use` / `tool_result`.
- **Rule & EWMA Latency Router + SSE Stall Watchdog (`internal/router`)**: `priority`, `ewma_latency`, `cost_tier`, and `round_robin` strategies, explicit fallback chains, per-provider circuit breakers (`closed` → `open` → `half_open`), pre-TTFT transparent failover, and mid-stream idle stall detection.

[0.3.4]: https://github.com/luoyeETH/routevcr/compare/v0.3.0...v0.3.4
[0.3.0]: https://github.com/luoyeETH/routevcr/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/luoyeETH/routevcr/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/luoyeETH/routevcr/releases/tag/v0.1.0
