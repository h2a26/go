// Package valkeyx opens Valkey clients the same way in every service (ADR-0004):
// traced commands (without values, which may hold personal data) and a ping at start.
package valkeyx

import (
	"context"
	"fmt"
	"time"

	"github.com/valkey-io/valkey-go"
	"github.com/valkey-io/valkey-go/valkeyotel"

	"github.com/h2a26/go/internal/config"
)

// Config says how to reach Valkey.
type Config struct {
	Addrs []string
	// TLS is on for ElastiCache; off locally.
	TLS bool
}

// ConfigFromEnv reads VALKEY_ADDR (comma-separated) and VALKEY_TLS.
func ConfigFromEnv(e *config.Env) Config {
	return Config{Addrs: e.List("VALKEY_ADDR", []string{"localhost:6379"}), TLS: e.Bool("VALKEY_TLS", false)}
}

// Open connects and pings. Command spans record the command name only.
func Open(ctx context.Context, c Config) (valkey.Client, error) {
	opt := valkey.ClientOption{InitAddress: c.Addrs, ConnWriteTimeout: 2 * time.Second}
	if c.TLS {
		opt.TLSConfig = tlsConfig()
	}
	cl, err := valkeyotel.NewClient(opt, valkeyotel.WithDBStatement(func(cmd []string) string {
		if len(cmd) == 0 {
			return ""
		}
		return cmd[0]
	}))
	if err != nil {
		return nil, fmt.Errorf("valkeyx: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := cl.Do(pctx, cl.B().Ping().Build()).Error(); err != nil {
		cl.Close()
		return nil, fmt.Errorf("valkeyx: ping %v: %w", c.Addrs, err)
	}
	return cl, nil
}
