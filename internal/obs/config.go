package obs

import (
	"log/slog"
	"os"
	"strings"
)

// Config says who is logging and where telemetry goes. Every field has an environment
// variable (ADR-0015 D2: configuration from the environment only).
type Config struct {
	Service string // OTEL_SERVICE_NAME, else the name passed to ConfigFromEnv
	Version string // build version
	Env     string // ENV: local, dev, staging, prod

	Level slog.Level // LOG_LEVEL: debug, info, warn, error (default info)

	// OTLPEndpoint receives traces and metrics (OTEL_EXPORTER_OTLP_ENDPOINT, gRPC, for
	// example http://localhost:4317). Empty: no exporters; spans still carry IDs so log
	// lines still get trace_id and span_id.
	OTLPEndpoint string
	// LogsOTLP also sends log records over OTLP (OTEL_LOGS_EXPORTER=otlp). Locally only:
	// in AWS the collector tails stdout (ADR-0014 D6).
	LogsOTLP bool
	// SampleRatio of new root traces kept (OTEL_TRACES_SAMPLER=always_on gives 1; default 1).
	// Production keeps everything here and decides at the collector's tail sampler.
	SampleRatio float64
}

// ConfigFromEnv reads the standard variables; service and version come from the binary.
func ConfigFromEnv(service, version string) Config {
	c := Config{Service: service, Version: version, Env: os.Getenv("ENV"), SampleRatio: 1,
		OTLPEndpoint: os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"),
		LogsOTLP:     strings.EqualFold(os.Getenv("OTEL_LOGS_EXPORTER"), "otlp")}
	if s := os.Getenv("OTEL_SERVICE_NAME"); s != "" {
		c.Service = s
	}
	if c.Env == "" {
		c.Env = "local"
	}
	c.Level = ParseLevel(os.Getenv("LOG_LEVEL"))
	if strings.EqualFold(os.Getenv("OTEL_TRACES_SAMPLER"), "always_off") {
		c.SampleRatio = 0
	}
	return c
}

// ParseLevel maps debug/info/warn/error to a level; anything else is info.
func ParseLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	return slog.LevelInfo
}
