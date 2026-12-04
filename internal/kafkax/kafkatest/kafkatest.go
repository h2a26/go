// Package kafkatest gives integration tests throwaway topics on the local broker.
// Tests are skipped unless TEST_KAFKA_BROKERS is set.
package kafkatest

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/h2a26/go/internal/kafkax"
)

// Config returns the broker config, or skips the test.
func Config(t testing.TB) kafkax.Config {
	t.Helper()
	b := os.Getenv("TEST_KAFKA_BROKERS")
	if b == "" {
		t.Skip("TEST_KAFKA_BROKERS not set; run `make up` and `make test-integration`")
	}
	return kafkax.Config{Brokers: strings.Split(b, ","), ClientID: "test"}
}

// Topics creates topics named prefix-<random>-<suffix> for each suffix ("" for the bare
// name) with the given partitions, deleted when the test ends. It returns their names.
func Topics(t testing.TB, prefix string, partitions int32, suffixes ...string) []string {
	t.Helper()
	cfg := Config(t)
	cl, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...))
	if err != nil {
		t.Fatal(err)
	}
	base := prefix + "-" + uuid.NewString()[:8]
	var names []string
	req := kmsg.NewPtrCreateTopicsRequest()
	req.TimeoutMillis = 10000
	for _, s := range suffixes {
		name := base + s
		names = append(names, name)
		rt := kmsg.NewCreateTopicsRequestTopic()
		rt.Topic, rt.NumPartitions, rt.ReplicationFactor = name, partitions, 1
		req.Topics = append(req.Topics, rt)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resp, err := req.RequestWith(ctx, cl)
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range resp.Topics {
		if err := kerr.ErrorForCode(rt.ErrorCode); err != nil {
			t.Fatalf("create %s: %v", rt.Topic, err)
		}
	}
	t.Cleanup(func() {
		del := kmsg.NewPtrDeleteTopicsRequest()
		del.TopicNames = names
		for _, n := range names {
			dt := kmsg.NewDeleteTopicsRequestTopic()
			dt.Topic = kmsg.StringPtr(n)
			del.Topics = append(del.Topics, dt)
		}
		_, _ = del.RequestWith(context.Background(), cl)
		cl.Close()
	})
	return names
}
