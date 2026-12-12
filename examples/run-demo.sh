#!/usr/bin/env bash
set -euo pipefail

# Run routevcr's self-contained local failover, VCR replay, fault-injection,
# and USD budget circuit breaker showcase with zero external API keys.
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

echo "==> Validating sample configs"
go run ./cmd/routevcr check-config -config examples/routevcr.yaml
go run ./cmd/routevcr check-config -config examples/ci-vcr-replay.yaml

echo
echo "==> Running self-contained routevcr demo"
go run ./cmd/routevcr demo
