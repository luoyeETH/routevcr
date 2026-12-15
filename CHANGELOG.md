# Changelog

All notable changes to `routevcr` will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.1.0] - 2026-12-15

### Added
- **Zero-dependency Go 1.25 gateway** (`CGO_ENABLED=0`, 6.9 MB static binary) with built-in YAML/JSON config loader and `${ENV:-default}` expansion.
- **Bidirectional OpenAI Chat Completions ↔ Anthropic Messages protocol translator**, supporting both non-streaming JSON and streaming SSE responses including multi-turn `tool_calls` / `tool_use` / `tool_result`.
- **Rule & EWMA latency router** supporting `priority`, `ewma_latency`, `cost_tier`, and `round_robin` strategies, explicit fallback chains, and per-provider circuit breakers (`closed` → `open` → `half_open`).
- **Mid-stream SSE stall watchdog** distinguishing pre-first-token (TTFT) stalls (enabling transparent failover before headers commit) from mid-stream idle stalls (tripping circuit breakers and emitting structured SSE errors).
- **Atomic token & USD budget circuit breaker** with integer nanodollar CAS reservations, per-virtual-key & per-session hard caps (`429` JSON + `X-RouteVCR-Budget-Remaining`), built-in model pricing table, and rolling-window RPM/TPM rate limits.
- **Deterministic VCR proxy (`passthrough` | `record` | `replay`)** with secret-redacting SHA-256 request canonicalization, human-readable JSON/JSONL cassettes capturing exact SSE frames + inter-chunk timing deltas, instant CI replay, and synthetic fault injection (`429`, `500`, `503`, `truncated-stream`, `latency-spike`).
- **Observability & offline Inspector UI**: Prometheus `/metrics` exposition, OTLP/JSON (`gen_ai.*`) span export (file or HTTP), bounded in-memory trace ring buffer, and `go:embed` dark-mode `/ui` inspector with zero CDN dependencies.
- **CLI subcommands**: `serve`, `check-config`, `cassettes list|inspect`, `demo`, and `version`, plus multi-stage `scratch` `Dockerfile`, runnable `examples/`, and GitHub Actions CI.
