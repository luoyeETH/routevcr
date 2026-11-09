package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// Duration wraps time.Duration for clean JSON and YAML string encoding (e.g. "15s", "250ms").
type Duration time.Duration

// Std converts Duration into a standard time.Duration.
func (d Duration) Std() time.Duration {
	return time.Duration(d)
}

// MarshalJSON encodes Duration as a Go duration string.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// UnmarshalJSON decodes either a duration string ("15s") or integer milliseconds.
func (d *Duration) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		*d = 0
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		if s == "" || s == "0" {
			*d = 0
			return nil
		}
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("invalid duration %q: %w", s, err)
		}
		*d = Duration(parsed)
		return nil
	}
	var ms int64
	if err := json.Unmarshal(trimmed, &ms); err != nil {
		return fmt.Errorf("duration must be string or integer milliseconds: %w", err)
	}
	*d = Duration(time.Duration(ms) * time.Millisecond)
	return nil
}

// ProviderType identifies the wire protocol spoken by an upstream provider.
type ProviderType string

const (
	ProviderOpenAI           ProviderType = "openai"
	ProviderAnthropic        ProviderType = "anthropic"
	ProviderOpenAICompatible ProviderType = "openai-compatible"
)

// VCRMode controls cassette recording and replay behavior.
type VCRMode string

const (
	VCRPassthrough VCRMode = "passthrough"
	VCRRecord      VCRMode = "record"
	VCRReplay      VCRMode = "replay"
)

// RoutingStrategy defines candidate ranking within a route rule.
type RoutingStrategy string

const (
	StrategyPriority    RoutingStrategy = "priority"
	StrategyEWMALatency RoutingStrategy = "ewma_latency"
	StrategyCostTier    RoutingStrategy = "cost_tier"
	StrategyRoundRobin  RoutingStrategy = "round_robin"
)

// Config is the root declarative configuration for routevcr.
type Config struct {
	Server    ServerConfig     `json:"server"`
	Providers []ProviderConfig `json:"providers"`
	Routes    []RouteRule      `json:"routes"`
	Budgets   BudgetConfig     `json:"budgets"`
	VCR       VCRConfig        `json:"vcr"`
	Telemetry TelemetryConfig  `json:"telemetry"`
	UI        UIConfig         `json:"ui"`
}

// ServerConfig controls the HTTP listener and request limits.
type ServerConfig struct {
	Listen          string   `json:"listen"`
	ReadTimeout     Duration `json:"read_timeout"`
	WriteTimeout    Duration `json:"write_timeout"`
	IdleTimeout     Duration `json:"idle_timeout"`
	ShutdownTimeout Duration `json:"shutdown_timeout"`
	MaxBodyBytes    int64    `json:"max_body_bytes"`
	RequestIDHeader string   `json:"request_id_header"`
}

// CircuitBreakerConfig configures per-provider failure isolation.
type CircuitBreakerConfig struct {
	FailureThreshold int      `json:"failure_threshold"`
	Cooldown         Duration `json:"cooldown"`
	HalfOpenMax      int      `json:"half_open_max"`
}

// ProviderConfig defines a single upstream LLM provider endpoint.
type ProviderConfig struct {
	Name              string               `json:"name"`
	Type              ProviderType         `json:"type"`
	BaseURL           string               `json:"base_url"`
	APIKey            string               `json:"api_key"`
	DefaultModel      string               `json:"default_model"`
	Models            []string             `json:"models"`
	CostTier          string               `json:"cost_tier"`
	Priority          int                  `json:"priority"`
	Weight            int                  `json:"weight"`
	Timeout           Duration             `json:"timeout"`
	FirstChunkTimeout Duration             `json:"first_chunk_timeout"`
	IdleChunkTimeout  Duration             `json:"idle_chunk_timeout"`
	Headers           map[string]string    `json:"headers"`
	AnthropicVersion  string               `json:"anthropic_version"`
	CircuitBreaker    CircuitBreakerConfig `json:"circuit_breaker"`
}

// RouteMatch holds matching predicates for a routing rule.
type RouteMatch struct {
	Model       string            `json:"model"`
	ModelPrefix string            `json:"model_prefix"`
	Headers     map[string]string `json:"headers"`
	CostTier    string            `json:"cost_tier"`
}

// RouteTarget points a route at a provider with an optional model rewrite.
type RouteTarget struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// RouteRule maps matching requests to primary targets and fallback providers.
type RouteRule struct {
	Name     string          `json:"name"`
	Match    RouteMatch      `json:"match"`
	Strategy RoutingStrategy `json:"strategy"`
	Targets  []RouteTarget   `json:"targets"`
	Fallback []RouteTarget   `json:"fallback"`
}

// ModelPriceConfig sets USD pricing per 1,000,000 input/output tokens.
type ModelPriceConfig struct {
	InputPer1M  float64 `json:"input_per_1m"`
	OutputPer1M float64 `json:"output_per_1m"`
}

// KeyBudgetPolicy defines hard spend/token circuit breakers and rate limits.
type KeyBudgetPolicy struct {
	MaxUSD           float64 `json:"max_usd"`
	MaxTokens        int64   `json:"max_tokens"`
	SessionMaxUSD    float64 `json:"session_max_usd"`
	SessionMaxTokens int64   `json:"session_max_tokens"`
	RPM              int     `json:"rpm"`
	TPM              int64   `json:"tpm"`
	HardStop         *bool   `json:"hard_stop"`
}

// IsHardStop reports whether budget breaches reject requests with HTTP 429.
func (p KeyBudgetPolicy) IsHardStop() bool {
	if p.HardStop == nil {
		return true
	}
	return *p.HardStop
}

// BudgetConfig configures virtual key policies and custom pricing overrides.
type BudgetConfig struct {
	Default *KeyBudgetPolicy            `json:"default"`
	Keys    map[string]KeyBudgetPolicy  `json:"keys"`
	Pricing map[string]ModelPriceConfig `json:"pricing"`
}

// FaultRuleConfig configures deterministic fault injection for resilience testing.
type FaultRuleConfig struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Model       string   `json:"model"`
	Path        string   `json:"path"`
	HeaderKey   string   `json:"header_key"`
	HeaderValue string   `json:"header_value"`
	AfterChunks int      `json:"after_chunks"`
	Delay       Duration `json:"delay"`
	EveryN      int      `json:"every_n"`
	Message     string   `json:"message"`
}

// VCRConfig configures deterministic request/response cassette recording and replay.
type VCRConfig struct {
	Mode              VCRMode           `json:"mode"`
	CassetteDir       string            `json:"cassette_dir"`
	ReplaySpeed       float64           `json:"replay_speed"`
	InstantReplay     *bool             `json:"instant_replay"`
	MatchHeaders      []string          `json:"match_headers"`
	StripHeaders      []string          `json:"strip_headers"`
	StripJSONFields   []string          `json:"strip_json_fields"`
	AllowHeaderFaults *bool             `json:"allow_header_faults"`
	Faults            []FaultRuleConfig `json:"faults"`
}

// IsInstantReplay reports whether replay skips inter-chunk timing delays.
func (v VCRConfig) IsInstantReplay() bool {
	if v.InstantReplay != nil {
		return *v.InstantReplay
	}
	return v.ReplaySpeed <= 0
}

// HeaderFaultsEnabled reports whether per-request X-RouteVCR-Fault injection is allowed.
func (v VCRConfig) HeaderFaultsEnabled() bool {
	if v.AllowHeaderFaults == nil {
		return true
	}
	return *v.AllowHeaderFaults
}

// TelemetryConfig controls Prometheus metrics, OTLP JSON export, and ring-buffer traces.
type TelemetryConfig struct {
	MetricsPath     string            `json:"metrics_path"`
	OTLPFile        string            `json:"otlp_file"`
	OTLPEndpoint    string            `json:"otlp_endpoint"`
	OTLPHeaders     map[string]string `json:"otlp_headers"`
	ServiceName     string            `json:"service_name"`
	TraceBufferSize int               `json:"trace_buffer_size"`
}

// UIConfig controls the embedded dark-mode inspector web UI.
type UIConfig struct {
	Enabled *bool  `json:"enabled"`
	Path    string `json:"path"`
}

// IsEnabled reports whether the embedded web UI is mounted.
func (u UIConfig) IsEnabled() bool {
	if u.Enabled == nil {
		return true
	}
	return *u.Enabled
}

var envPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// expandEnvVars expands ${VAR} and ${VAR:-default} references using os.LookupEnv.
func expandEnvVars(input []byte) []byte {
	return envPattern.ReplaceAllFunc(input, func(match []byte) []byte {
		sub := envPattern.FindSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		name := string(sub[1])
		if val, ok := os.LookupEnv(name); ok && val != "" {
			return []byte(val)
		}
		if len(sub) >= 3 && len(sub[2]) > 0 {
			return sub[2]
		}
		return []byte("")
	})
}

// LoadFile loads, expands environment variables, applies defaults, and validates a YAML or JSON config file.
func LoadFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	return Parse(data)
}

// Parse decodes YAML or JSON bytes into a validated Config.
func Parse(raw []byte) (*Config, error) {
	expanded := expandEnvVars(raw)
	jsonBytes, err := parseYAMLToJSON(expanded)
	if err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(jsonBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// ApplyDefaults fills sensible production defaults for omitted fields.
func (c *Config) ApplyDefaults() {
	if c.Server.Listen == "" {
		c.Server.Listen = ":8080"
	}
	if c.Server.ReadTimeout == 0 {
		c.Server.ReadTimeout = Duration(30 * time.Second)
	}
	if c.Server.IdleTimeout == 0 {
		c.Server.IdleTimeout = Duration(120 * time.Second)
	}
	if c.Server.ShutdownTimeout == 0 {
		c.Server.ShutdownTimeout = Duration(15 * time.Second)
	}
	if c.Server.MaxBodyBytes <= 0 {
		c.Server.MaxBodyBytes = 10 << 20
	}
	if c.Server.RequestIDHeader == "" {
		c.Server.RequestIDHeader = "X-Request-Id"
	}

	for i := range c.Providers {
		p := &c.Providers[i]
		if p.Type == "" {
			p.Type = ProviderOpenAI
		}
		if p.BaseURL == "" {
			switch p.Type {
			case ProviderOpenAI:
				p.BaseURL = "https://api.openai.com"
			case ProviderAnthropic:
				p.BaseURL = "https://api.anthropic.com"
			}
		}
		p.BaseURL = strings.TrimRight(p.BaseURL, "/")
		if p.CostTier == "" {
			p.CostTier = "balanced"
		}
		if p.Priority == 0 {
			p.Priority = 100
		}
		if p.Weight <= 0 {
			p.Weight = 1
		}
		if p.Timeout == 0 {
			p.Timeout = Duration(60 * time.Second)
		}
		if p.FirstChunkTimeout == 0 {
			p.FirstChunkTimeout = Duration(15 * time.Second)
		}
		if p.IdleChunkTimeout == 0 {
			p.IdleChunkTimeout = Duration(10 * time.Second)
		}
		if p.AnthropicVersion == "" {
			p.AnthropicVersion = "2023-06-01"
		}
		if p.CircuitBreaker.FailureThreshold <= 0 {
			p.CircuitBreaker.FailureThreshold = 3
		}
		if p.CircuitBreaker.Cooldown == 0 {
			p.CircuitBreaker.Cooldown = Duration(30 * time.Second)
		}
		if p.CircuitBreaker.HalfOpenMax <= 0 {
			p.CircuitBreaker.HalfOpenMax = 1
		}
	}

	for i := range c.Routes {
		if c.Routes[i].Strategy == "" {
			c.Routes[i].Strategy = StrategyPriority
		}
		if c.Routes[i].Name == "" {
			c.Routes[i].Name = fmt.Sprintf("route-%d", i+1)
		}
	}

	if c.VCR.Mode == "" {
		c.VCR.Mode = VCRPassthrough
	}
	if c.VCR.CassetteDir == "" {
		c.VCR.CassetteDir = "./cassettes"
	}
	if len(c.VCR.StripHeaders) == 0 {
		c.VCR.StripHeaders = []string{
			"authorization",
			"x-api-key",
			"x-request-id",
			"x-routevcr-key",
			"x-routevcr-session",
			"x-routevcr-fault",
			"cookie",
			"proxy-authorization",
			"user-agent",
			"date",
		}
	}
	if len(c.VCR.StripJSONFields) == 0 {
		c.VCR.StripJSONFields = []string{"user", "request_id"}
	}
	for i := range c.VCR.Faults {
		if c.VCR.Faults[i].EveryN <= 0 {
			c.VCR.Faults[i].EveryN = 1
		}
	}

	if c.Telemetry.MetricsPath == "" {
		c.Telemetry.MetricsPath = "/metrics"
	}
	if c.Telemetry.ServiceName == "" {
		c.Telemetry.ServiceName = "routevcr"
	}
	if c.Telemetry.TraceBufferSize <= 0 {
		c.Telemetry.TraceBufferSize = 500
	}
	if c.UI.Path == "" {
		c.UI.Path = "/ui"
	}
}

// Validate verifies structural and semantic invariants of the configuration.
func (c *Config) Validate() error {
	var errs []string

	switch c.VCR.Mode {
	case VCRPassthrough, VCRRecord, VCRReplay:
	default:
		errs = append(errs, fmt.Sprintf("vcr.mode must be passthrough, record, or replay (got %q)", c.VCR.Mode))
	}

	if c.VCR.Mode != VCRReplay && len(c.Providers) == 0 {
		errs = append(errs, "at least one provider is required unless vcr.mode is replay")
	}

	providerNames := make(map[string]struct{}, len(c.Providers))
	for i, p := range c.Providers {
		if strings.TrimSpace(p.Name) == "" {
			errs = append(errs, fmt.Sprintf("providers[%d].name is required", i))
			continue
		}
		if _, dup := providerNames[p.Name]; dup {
			errs = append(errs, fmt.Sprintf("duplicate provider name %q", p.Name))
		}
		providerNames[p.Name] = struct{}{}

		switch p.Type {
		case ProviderOpenAI, ProviderAnthropic, ProviderOpenAICompatible:
		default:
			errs = append(errs, fmt.Sprintf("provider %q has unsupported type %q", p.Name, p.Type))
		}
		if p.BaseURL == "" {
			errs = append(errs, fmt.Sprintf("provider %q requires base_url", p.Name))
		}
		switch p.CostTier {
		case "cheap", "balanced", "premium":
		default:
			errs = append(errs, fmt.Sprintf("provider %q has invalid cost_tier %q (use cheap|balanced|premium)", p.Name, p.CostTier))
		}
	}

	for _, r := range c.Routes {
		switch r.Strategy {
		case StrategyPriority, StrategyEWMALatency, StrategyCostTier, StrategyRoundRobin:
		default:
			errs = append(errs, fmt.Sprintf("route %q has invalid strategy %q", r.Name, r.Strategy))
		}
		if len(r.Targets) == 0 {
			errs = append(errs, fmt.Sprintf("route %q must define at least one target", r.Name))
		}
		for _, t := range r.Targets {
			if _, ok := providerNames[t.Provider]; !ok {
				errs = append(errs, fmt.Sprintf("route %q references unknown target provider %q", r.Name, t.Provider))
			}
		}
		for _, fb := range r.Fallback {
			if _, ok := providerNames[fb.Provider]; !ok {
				errs = append(errs, fmt.Sprintf("route %q references unknown fallback provider %q", r.Name, fb.Provider))
			}
		}
	}

	for key, pol := range c.Budgets.Keys {
		if err := validateBudgetPolicy(key, pol); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if c.Budgets.Default != nil {
		if err := validateBudgetPolicy("default", *c.Budgets.Default); err != nil {
			errs = append(errs, err.Error())
		}
	}

	for i, f := range c.VCR.Faults {
		switch f.Type {
		case "429", "500", "503", "truncated-stream", "latency-spike":
		default:
			errs = append(errs, fmt.Sprintf("vcr.faults[%d] has unsupported type %q", i, f.Type))
		}
	}

	if len(errs) > 0 {
		return errors.New("invalid configuration:\n  - " + strings.Join(errs, "\n  - "))
	}
	return nil
}

func validateBudgetPolicy(name string, p KeyBudgetPolicy) error {
	if p.MaxUSD < 0 || p.MaxTokens < 0 || p.SessionMaxUSD < 0 || p.SessionMaxTokens < 0 || p.RPM < 0 || p.TPM < 0 {
		return fmt.Errorf("budget policy %q cannot contain negative limits", name)
	}
	return nil
}
