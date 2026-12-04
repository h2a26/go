// Package kafkax is the Kafka client set-up every service shares (conventions §6,
// ADR-0003, ADR-0014): connection options for local brokers and MSK (TLS, IAM), a
// producer whose records carry CloudEvents and W3C trace headers, and a consumer loop
// that handles each record with retries, sends poison records to a DLQ, and commits
// offsets only after the handler's effect is durable.
package kafkax

import (
	"context"
	"crypto/tls"
	"fmt"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/twmb/franz-go/pkg/kgo"
	kaws "github.com/twmb/franz-go/pkg/sasl/aws"

	"github.com/h2a26/go/internal/config"
)

// Config says how to reach the brokers.
type Config struct {
	Brokers []string
	// TLS is on for MSK; off for the local broker.
	TLS bool
	// IAM signs in with AWS_MSK_IAM using the default AWS credential chain (EKS Pod
	// Identity in production). It implies TLS.
	IAM bool
	// ClientID names the service in broker logs and quotas.
	ClientID string
}

// ConfigFromEnv reads KAFKA_BROKERS, KAFKA_TLS and KAFKA_IAM.
func ConfigFromEnv(e *config.Env, service string) Config {
	return Config{
		Brokers:  e.List("KAFKA_BROKERS", []string{"localhost:9092"}),
		TLS:      e.Bool("KAFKA_TLS", false),
		IAM:      e.Bool("KAFKA_IAM", false),
		ClientID: service,
	}
}

// Opts returns the connection options shared by producers and consumers.
func (c Config) Opts(ctx context.Context) ([]kgo.Opt, error) {
	if len(c.Brokers) == 0 {
		return nil, fmt.Errorf("kafkax: no brokers")
	}
	opts := []kgo.Opt{kgo.SeedBrokers(c.Brokers...)}
	if c.ClientID != "" {
		opts = append(opts, kgo.ClientID(c.ClientID))
	}
	if c.TLS || c.IAM {
		opts = append(opts, kgo.DialTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12}))
	}
	if c.IAM {
		cfg, err := awsconfig.LoadDefaultConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("kafkax: aws config: %w", err)
		}
		// The SDK's cached provider picks up rotated Pod Identity credentials on reconnect.
		opts = append(opts, kgo.SASL(kaws.ManagedStreamingIAM(func(ctx context.Context) (kaws.Auth, error) {
			cr, err := cfg.Credentials.Retrieve(ctx)
			if err != nil {
				return kaws.Auth{}, err
			}
			return kaws.Auth{AccessKey: cr.AccessKeyID, SecretKey: cr.SecretAccessKey, SessionToken: cr.SessionToken, UserAgent: c.ClientID}, nil
		})))
	}
	return opts, nil
}
