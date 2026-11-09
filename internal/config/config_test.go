package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseYAMLConfigFull(t *testing.T) {
	t.Setenv("TEST_OPENAI_KEY", "sk-test-openai")
	t.Setenv("TEST_ANTHROPIC_KEY", "sk-ant-test")

	yamlInput := `
# Full routevcr gateway configuration
server:
  listen: ":18080"
  read_timeout: 15s
  idle_timeout: 90s
  max_body_bytes: 5242880

providers:
  - name: openai-primary
    type: openai
    base_url: "https://api.openai.com" # trailing comment
    api_key: "${TEST_OPENAI_KEY}"
    default_model: gpt-4o-mini
    models: [gpt-4o, gpt-4o-mini]
    cost_tier: cheap
    priority: 10
    first_chunk_timeout: 8s
    idle_chunk_timeout: 4s
    headers: {X-Custom: "hello#world", X-Env: prod}
    circuit_breaker:
      failure_threshold: 4
      cooldown: 20s

  - name: anthropic-backup
    type: anthropic
    api_key: "${TEST_ANTHROPIC_KEY}"
    default_model: claude-3-5-sonnet-20241022
    models:
      - claude-3-5-sonnet-20241022
      - claude-sonnet-4-20250514
    cost_tier: premium
    priority: 20

routes:
  - name: fast-alias
    match:
      model: fast
      headers:
        X-Tier: agent
    strategy: ewma_latency
    targets:
      - provider: openai-primary
        model: gpt-4o-mini
    fallback:
      - provider: anthropic-backup
        model: claude-3-5-sonnet-20241022

budgets:
  default:
    max_usd: 10.5
    max_tokens: 500000
    rpm: 60
    tpm: 100000
    hard_stop: true
  keys:
    agent-dev:
      max_usd: 2.0
      session_max_usd: 0.25
      rpm: 15
  pricing:
    custom-model:
      input_per_1m: 0.5
      output_per_1m: 1.5

vcr:
  mode: record
  cassette_dir: "${CUSTOM_CASSETTE_DIR:-./testdata/cassettes}"
  replay_speed: 2.0
  instant_replay: false
  faults:
    - name: rate-limit-probe
      type: "429"
      model: flaky-model
      every_n: 2
      message: "synthetic rate limit"

telemetry:
  metrics_path: /metrics
  otlp_file: ./traces.jsonl
  trace_buffer_size: 250

ui:
  enabled: true
  path: /ui
`

	cfg, err := Parse([]byte(yamlInput))
	if err != nil {
		t.Fatalf("Parse YAML failed: %v", err)
	}

	if cfg.Server.Listen != ":18080" {
		t.Fatalf("expected listen :18080, got %q", cfg.Server.Listen)
	}
	if cfg.Server.ReadTimeout.Std() != 15*time.Second {
		t.Fatalf("expected read_timeout 15s, got %v", cfg.Server.ReadTimeout.Std())
	}
	if len(cfg.Providers) != 2 {
		t.Fatalf("expected 2 providers, got %d", len(cfg.Providers))
	}
	p0 := cfg.Providers[0]
	if p0.APIKey != "sk-test-openai" {
		t.Fatalf("expected expanded openai key, got %q", p0.APIKey)
	}
	if p0.Headers["X-Custom"] != "hello#world" {
		t.Fatalf("expected # inside quotes preserved, got %q", p0.Headers["X-Custom"])
	}
	if len(p0.Models) != 2 || p0.Models[1] != "gpt-4o-mini" {
		t.Fatalf("unexpected models: %#v", p0.Models)
	}
	p1 := cfg.Providers[1]
	if p1.BaseURL != "https://api.anthropic.com" {
		t.Fatalf("expected default anthropic base_url, got %q", p1.BaseURL)
	}
	if p1.AnthropicVersion != "2023-06-01" {
		t.Fatalf("expected default anthropic_version, got %q", p1.AnthropicVersion)
	}

	if len(cfg.Routes) != 1 || cfg.Routes[0].Strategy != StrategyEWMALatency {
		t.Fatalf("unexpected routes: %#v", cfg.Routes)
	}
	if cfg.Routes[0].Match.Headers["X-Tier"] != "agent" {
		t.Fatalf("unexpected route match headers: %#v", cfg.Routes[0].Match.Headers)
	}
	if cfg.Budgets.Keys["agent-dev"].SessionMaxUSD != 0.25 {
		t.Fatalf("unexpected agent-dev session budget: %#v", cfg.Budgets.Keys["agent-dev"])
	}
	if cfg.VCR.Mode != VCRRecord || cfg.VCR.CassetteDir != "./testdata/cassettes" {
		t.Fatalf("unexpected vcr config: %#v", cfg.VCR)
	}
	if cfg.VCR.IsInstantReplay() {
		t.Fatalf("expected instant_replay=false")
	}
	if len(cfg.VCR.Faults) != 1 || cfg.VCR.Faults[0].Type != "429" || cfg.VCR.Faults[0].EveryN != 2 {
		t.Fatalf("unexpected fault rule: %#v", cfg.VCR.Faults)
	}
	if cfg.Telemetry.TraceBufferSize != 250 {
		t.Fatalf("expected trace_buffer_size 250, got %d", cfg.Telemetry.TraceBufferSize)
	}
}

func TestParseJSONConfigAndLoadFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	content := `{
		"vcr": { "mode": "replay", "cassette_dir": "./cassettes" },
		"telemetry": { "trace_buffer_size": 100 }
	}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile JSON failed: %v", err)
	}
	if cfg.VCR.Mode != VCRReplay {
		t.Fatalf("expected replay mode, got %q", cfg.VCR.Mode)
	}
	if !cfg.VCR.IsInstantReplay() {
		t.Fatalf("expected default instant replay true")
	}
	if !cfg.UI.IsEnabled() {
		t.Fatalf("expected UI enabled by default")
	}
}

func TestConfigValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "missing providers in passthrough",
			raw:  "vcr:\n  mode: passthrough\n",
			want: "at least one provider",
		},
		{
			name: "unknown provider in route",
			raw: `
providers:
  - name: p1
    type: openai
routes:
  - name: r1
    targets:
      - provider: missing
`,
			want: `unknown target provider "missing"`,
		},
		{
			name: "invalid fault type",
			raw: `
vcr:
  mode: replay
  faults:
    - type: bogus
`,
			want: `unsupported type "bogus"`,
		},
		{
			name: "negative budget",
			raw: `
vcr:
  mode: replay
budgets:
  keys:
    k1:
      max_usd: -5
`,
			want: "cannot contain negative limits",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.raw))
			if err == nil {
				t.Fatalf("expected validation error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q did not contain %q", err.Error(), tc.want)
			}
		})
	}
}
