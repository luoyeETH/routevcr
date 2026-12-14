# routevcr

[![CI](https://github.com/luoyeETH/routevcr/actions/workflows/ci.yml/badge.svg)](https://github.com/luoyeETH/routevcr/actions/workflows/ci.yml)
[![Go 1.25+](https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Dependencies: Zero](https://img.shields.io/badge/dependencies-0%20stdlib--only-2ea043)](#architecture)
[![Binary: 6.9 MB](https://img.shields.io/badge/static%20binary-6.9%20MB-1f6feb)](#docker)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

**Single-Binary Go Multi-Model Router, Budget Circuit Breaker & Deterministic SSE VCR Proxy.**

`routevcr` is a zero-dependency (`CGO_ENABLED=0`), sub-millisecond LLM inference gateway built for autonomous agent workloads and deterministic CI pipelines. Route OpenAI and Anthropic streams across providers with bidirectional protocol translation, protect production spend with lock-free atomic USD/token circuit breakers, survive stalled SSE upstreams automatically, and record/replay streaming cassettes offline with synthetic fault injection.

---

## Why `routevcr`?

| Capability | `routevcr` | LiteLLM | Bifrost | tokentape |
| :--- | :---: | :---: | :---: | :---: |
| Single static binary, zero external deps | **6.9 MB Go** | Python + DB | Go + infra | CLI proxy |
| Bidirectional OpenAI ↔ Anthropic (SSE + tools) | **Yes** | Yes | Yes | No |
| Pre-TTFT & mid-stream SSE stall watchdog failover | **Yes** | Retries only | Partial | No |
| Lock-free atomic USD/token & session breaker (`429`) | **Yes** | DB-backed | Enterprise | No |
| Deterministic SSE VCR (`record` / offline `replay`) | **Yes** | No | No | Yes |
| Built-in CI fault injector (`429`/`500`/`truncated-stream`) | **Yes** | No | No | Partial |
| Offline `go:embed` Inspector UI + `/metrics` + OTLP JSON | **Yes** | External UI | External | No |

---

## Architecture

```mermaid
flowchart LR
    Client["Agent / SDK Client<br/>OpenAI or Anthropic"] --> Gateway["HTTP Gateway<br/>Request ID & Auth"]
    Gateway --> Fault["Fault Injector<br/>429 · 500 · truncated-stream · latency"]
    Fault --> Budget["Atomic Budget Breaker<br/>Key/Session USD · Tokens · RPM/TPM"]
    Budget --> Mode{"VCR Mode"}
    Mode -- "replay" --> Replay["Offline VCR Replayer<br/>SHA-256 Canonical Store"]
    Mode -- "passthrough / record" --> Router["Rule & EWMA Router<br/>Circuit Breakers & Fallback"]
    Router --> Translate["Bidirectional Codec<br/>OpenAI <-> Anthropic JSON & SSE"]
    Translate --> Watchdog["SSE Stall Watchdog<br/>TTFT & Idle Chunk Guard"]
    Watchdog --> Upstreams["Upstream Providers<br/>OpenAI · Anthropic · Compatible"]
    Watchdog -. "record" .-> Replay
    Gateway --> Obs["Telemetry<br/>Prometheus /metrics · OTLP JSON · /ui"]
```

---

## Quickstart

### 1. Run the Self-Contained Showcase (Zero API Keys Required)

Clone and run `routevcr demo` to execute a complete local loop using ephemeral localhost mock OpenAI & Anthropic SSE upstreams:

```bash
git clone https://github.com/luoyeETH/routevcr.git
cd routevcr
go run ./cmd/routevcr demo
```

Captured output:

```text
routevcr demo — single-binary multi-model router, budget breaker & SSE VCR
--------------------------------------------------------------------------
[1/5] Live SSE Stall Failover + OpenAI->Anthropic Translation + VCR Record
      status=200 provider=anthropic-backup translated=true failovers=1 cassette=5be6fba2f92c22c150a2b7a9b0551287 (84ms)
      streamed: 7 chunks | text="Failover succeeded via Anthropic. Checking wallet status." | tool=get_status({"service":"gateway"})

[2/5] Offline Deterministic SSE VCR Replay (all upstreams shut down)
      status=200 vcr=replay cassette=5be6fba2f92c22c150a2b7a9b0551287 byte_identical=true latency=916µs

[3/5] Synthetic Fault Injection (X-RouteVCR-Fault: truncated-stream:2)
      status=200 fault=truncated-stream chunks_emitted=2/7 (stream cleanly truncated)

[4/5] Runaway-Agent USD Budget Circuit Breaker (key=agent-demo, cap=$0.008)
      status=429 reason=key_usd_budget_exceeded X-RouteVCR-Budget-Remaining=0.000000

[5/5] Prometheus Telemetry Snapshot (/metrics)
      routevcr_budget_rejections_total{key="agent-demo",reason="key_usd_budget_exceeded"} 1
      routevcr_failovers_total{from_provider="openai-primary",reason="first_chunk_stall",to_provider="anthropic-backup"} 1
      routevcr_vcr_events_total{mode="record",result="saved"} 3
--------------------------------------------------------------------------
Demo complete: zero external API keys used.
```

### 2. Build & Run the Gateway

```bash
# Build a stripped static binary (~6.9 MB, zero CGo)
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o routevcr ./cmd/routevcr

# Validate your config
./routevcr check-config -config examples/routevcr.yaml

# Start the gateway (serves /v1/chat/completions, /v1/messages, /metrics, /ui)
export OPENAI_API_KEY="sk-..."
export ANTHROPIC_API_KEY="sk-ant-..."
./routevcr serve -config examples/routevcr.yaml
```

### 3. Record Once, Replay Offline Forever in CI

```bash
# Record live agent runs into human-readable JSON cassettes (secrets auto-redacted)
./routevcr serve -config examples/routevcr.yaml -vcr-mode record -cassette-dir ./cassettes

# Inspect recorded cassettes
./routevcr cassettes list -dir ./cassettes
./routevcr cassettes inspect -dir ./cassettes <cassette-key>

# Replay 100% offline in CI (zero API keys, zero network calls, instant SSE timing)
./routevcr serve -config examples/ci-vcr-replay.yaml -cassette-dir ./cassettes
```

---

## Key Features

### Bidirectional Protocol Translation (`internal/protocol`)
- Exposes both OpenAI `POST /v1/chat/completions` and Anthropic `POST /v1/messages`.
- Seamlessly translates requests, non-streaming responses, and streaming SSE deltas (`text_delta`, `input_json_delta`, `tool_use` ↔ `tool_calls`, `tool_result` ↔ `tool` role messages, `stop_reason` ↔ `finish_reason`, and token usage) in both directions.
- Built on an unbounded `bufio.Reader` SSE codec immune to `bufio.Scanner` 64 KB buffer limits on large tool payloads.

### EWMA Routing, Circuit Breakers & SSE Stall Watchdog (`internal/router`)
- Match rules by exact model alias, model prefix, request headers, or cost tier (`cheap` / `balanced` / `premium`), with strategies `priority`, `ewma_latency`, `cost_tier`, and `round_robin`.
- **Pre-commit TTFT stall failover**: waits for the first upstream SSE event before committing HTTP headers; if a provider hangs before first token, `routevcr` transparently fails over to the next healthy fallback candidate.
- **Mid-stream idle stall watchdog**: detects silent streams mid-generation, trips the provider's circuit breaker, and emits a structured SSE `error` event so agent loops never hang indefinitely.

### Atomic Runaway-Agent Budget Circuit Breaker (`internal/budget`)
- Lock-free `atomic.Int64` nanodollar (`1e-9 USD`) CAS reservations prevent concurrent agent bursts from overspending hard USD or token ceilings.
- Enforces both per-virtual-key (`Authorization: Bearer <key>` / `X-RouteVCR-Key`) and per-session (`X-RouteVCR-Session`) caps alongside rolling 60-second RPM/TPM limits.
- Emits `429 Too Many Requests` JSON with structured budget metadata and headers (`X-RouteVCR-Budget-Remaining`, `X-RouteVCR-Budget-Used`, `X-RouteVCR-Budget-Limit`, `X-RouteVCR-Cost-USD`).

### Deterministic SSE VCR & Synthetic Fault Injection (`internal/vcr`)
- Strips credentials (`Authorization`, `X-Api-Key`, `Cookie`) and volatile request fields (`user`, `request_id`), sorts JSON keys recursively, and hashes canonical payloads with SHA-256.
- Persists human-readable JSON cassettes (with JSONL export support) recording exact SSE frames and inter-chunk millisecond deltas.
- Inject deterministic CI faults via declarative config rules (`every_n`, `model`, `path`) or per-request header `X-RouteVCR-Fault`:
  - `429`, `500`, `503`
  - `truncated-stream:2` (emit first 2 SSE chunks, then truncate cleanly)
  - `latency-spike:250ms`

### Observability & Embedded Inspector UI (`internal/telemetry`, `internal/ui`)
- **Prometheus `/metrics`**: request totals, duration & TTFT histograms, token/USD counters by virtual key & model, failover counts, budget rejections, VCR hits/misses, and provider health gauges.
- **OTLP/JSON Exporter**: emits OpenTelemetry Trace JSON spans with `gen_ai.*` semantic attributes to a local JSONL file (`telemetry.otlp_file`) and/or an HTTP OTLP collector (`telemetry.otlp_endpoint`).
- **Offline Inspector UI (`/ui`)**: dark-mode SPA embedded via `go:embed` with zero external CDN dependencies, backed by `/api/traces`, `/api/budgets`, `/api/providers`, and `/api/cassettes`.

---

## Response & Control Headers

| Header | Direction | Purpose |
| :--- | :--- | :--- |
| `X-RouteVCR-Key` | Request | Explicit virtual key for budget accounting (falls back to `Bearer` / `x-api-key`) |
| `X-RouteVCR-Session` | Request | Scopes per-session USD & token caps for an individual agent run |
| `X-RouteVCR-Fault` | Request | On-demand synthetic fault (`429`, `500`, `503`, `truncated-stream:N`, `latency-spike:100ms`) |
| `X-RouteVCR-Provider` | Response | Upstream provider that served the request |
| `X-RouteVCR-Model` | Response | Resolved upstream model after rule/rewrite evaluation |
| `X-RouteVCR-Translated` | Response | `true` when OpenAI ↔ Anthropic protocol translation occurred |
| `X-RouteVCR-Failovers` | Response | Number of upstream failovers before completion |
| `X-RouteVCR-VCR` | Response | VCR status (`passthrough`, `record`, `replay`, `miss`) |
| `X-RouteVCR-Cassette` | Response | Deterministic 32-hex cassette key |
| `X-RouteVCR-Budget-Remaining` | Response | Remaining USD budget for the virtual key |
| `X-RouteVCR-Cost-USD` | Response | Reconciled request cost in USD |

---

## Benchmarks

Measured with `go test -run=^$ -bench=. -benchmem ./internal/...` on `linux/amd64` (AMD EPYC 9575F, Go 1.25.5):

| Benchmark | Latency / op | Bytes / op | Allocs / op | What it measures |
| :--- | ---: | ---: | ---: | :--- |
| `BenchmarkBudgetReserveReconcile` | **555 ns** | 648 B | 2 | Atomic CAS USD reserve + reconcile |
| `BenchmarkCanonicalizeRequest` | **7.49 µs** | 4,883 B | 77 | Secret redaction + canonical JSON SHA-256 |
| `BenchmarkOpenAIRequestToAnthropic` | **9.85 µs** | 2,706 B | 39 | Full OpenAI → Anthropic request + tools |
| `BenchmarkSSETranslateAnthropicToOpenAI` | **12.19 µs** | 6,252 B | 96 | 6-frame Anthropic → OpenAI SSE stream |
| `BenchmarkProxyVCRReplaySSE` | **43.12 µs** | 18,728 B | 188 | Full HTTP offline SSE cassette replay |
| `BenchmarkProxyPassthrough` | **185.69 µs** | 25,717 B | 286 | End-to-end HTTP proxy + budget + metrics |
| `BenchmarkProxySSEStream` | **259.29 µs** | 63,181 B | 339 | End-to-end SSE proxy + stall watchdog |

---

## Docker

Build a minimal `scratch` container (~9 MB total image including CA certificates):

```bash
docker build -t routevcr:local .

# Run offline VCR replay in CI or local dev
docker run --rm -p 8080:8080 \
  -v "$(pwd)/examples/ci-vcr-replay.yaml:/etc/routevcr.yaml:ro" \
  -v "$(pwd)/cassettes:/cassettes" \
  routevcr:local serve -config /etc/routevcr.yaml -cassette-dir /cassettes
```

---

## Development & Verification

```bash
go vet ./...
go test -race -cover ./...
go test -run=^$ -bench=. -benchmem ./internal/...
./examples/run-demo.sh
```

---

## Verifiable Agent Stack

`routevcr` is part of a cohesive open-source infrastructure stack for deterministic, auditable AI agents:

| Boundary | Repository | Role |
| :--- | :--- | :--- |
| Value & Web3 | [`txward`](https://github.com/luoyeETH/txward) | Deterministic x402 payment, EVM calldata & ERC-8004 policy firewall |
| Tool Contracts | [`mcp-ratchet`](https://github.com/luoyeETH/mcp-ratchet) | Zero-LLM CI schema lockfile, rug-pull scanner & context-tax gate for MCP |
| **Inference & Streaming** | **[`routevcr`](https://github.com/luoyeETH/routevcr)** | **Single-binary Go multi-model router, budget breaker & SSE VCR proxy** |
| State & Context | [`episodag`](https://github.com/luoyeETH/episodag) | SQLite causal-episodic memory, branching & deterministic context compiler |
| Eval & Observability | [`trajgauge`](https://github.com/luoyeETH/trajgauge) | Deterministic agent trajectory assertion engine, divergence differ & profiler |

---

## License

MIT © 2026 [luoyeETH](https://github.com/luoyeETH)
