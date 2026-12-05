package engine

import (
	"context"
	"crypto/tls"
	"strconv"
	"sync/atomic"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/twmb/franz-go/pkg/kgo"
	kaws "github.com/twmb/franz-go/pkg/sasl/aws"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	"github.com/h2a26/go/internal/geo"
)

// KafkaSink produces pings to location.driver.ping.v1 as the gateway would (gateway TSD
// §3.4): key driver_id, protobuf LocationPing, gw_received_at and proto headers. It
// bypasses the gateway so S-03 can load the location service on its own.
type KafkaSink struct {
	cl     *kgo.Client
	topic  string
	failed atomic.Int64
	err    atomic.Pointer[error]
}

// KafkaOptions say how to reach the brokers.
type KafkaOptions struct {
	Brokers []string
	Topic   string
	TLS     bool
	// IAM signs in with AWS_MSK_IAM using the default AWS credential chain (EKS Pod
	// Identity, IRSA, instance role or environment). It implies TLS (MSK port 9098).
	IAM bool
}

// iamAuth returns a SASL credential source backed by the AWS SDK's cached provider, so
// rotated Pod Identity credentials are picked up on reconnect.
func iamAuth(ctx context.Context) (func(context.Context) (kaws.Auth, error), error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (kaws.Auth, error) {
		c, err := cfg.Credentials.Retrieve(ctx)
		if err != nil {
			return kaws.Auth{}, err
		}
		return kaws.Auth{AccessKey: c.AccessKeyID, SecretKey: c.SecretAccessKey, SessionToken: c.SessionToken, UserAgent: "fleetsim"}, nil
	}, nil
}

// KafkaClientOpts are the connection options (brokers, TLS, IAM) shared by the ping
// producer and the device.outbound.v1 consumer.
func KafkaClientOpts(o KafkaOptions) ([]kgo.Opt, error) {
	opts := []kgo.Opt{kgo.SeedBrokers(o.Brokers...)}
	if o.TLS || o.IAM {
		opts = append(opts, kgo.DialTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12}))
	}
	if o.IAM {
		auth, err := iamAuth(context.Background())
		if err != nil {
			return nil, err
		}
		opts = append(opts, kgo.SASL(kaws.ManagedStreamingIAM(auth)))
	}
	return opts, nil
}

// NewKafkaSink connects to the brokers.
func NewKafkaSink(o KafkaOptions) (*KafkaSink, error) {
	topic := o.Topic
	opts, err := KafkaClientOpts(o)
	if err != nil {
		return nil, err
	}
	opts = append(opts,
		kgo.DefaultProduceTopic(topic),
		kgo.ProducerLinger(5*time.Millisecond),
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.MaxBufferedRecords(1<<20),
	)
	cl, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, err
	}
	return &KafkaSink{cl: cl, topic: topic}, nil
}

// Ping implements Sink. Produce is asynchronous; the first error is returned on a later call.
func (k *KafkaSink) Ping(p Ping) error {
	if e := k.err.Load(); e != nil {
		return *e
	}
	now := time.Now()
	msg := &locationv1.LocationPing{
		DriverId: p.DriverID, DeviceId: "sim-" + p.DriverID, GwReceivedAtMs: now.UnixMilli(), Proto: "sim",
		Point: &devicev1.LocationPoint{
			Seq: p.Seq, LatE7: geo.E7(p.Pos.Lat), LngE7: geo.E7(p.Pos.Lng), AccuracyM: 8,
			HeadingDeg: uint32(p.Heading), SpeedDmps: uint32(p.SpeedMps * 10), RecordedAtMs: p.At.UnixMilli(),
		},
	}
	b, err := proto.Marshal(msg)
	if err != nil {
		return err
	}
	rec := &kgo.Record{Key: []byte(p.DriverID), Value: b, Headers: []kgo.RecordHeader{
		{Key: "gw_received_at", Value: []byte(strconv.FormatInt(now.UnixMilli(), 10))},
		{Key: "proto", Value: []byte("sim")},
		{Key: "ce_type", Value: []byte("rh.location.v1.LocationPing")},
		{Key: "ce_source", Value: []byte("device-gateway")}, /* stands in for the gateway (TM-22 producer check) */
	}}
	k.cl.Produce(context.Background(), rec, func(_ *kgo.Record, err error) {
		if err != nil && k.failed.Add(1) == 1 {
			k.err.Store(&err)
		}
	})
	return nil
}

// Close flushes and disconnects.
func (k *KafkaSink) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := k.cl.Flush(ctx)
	k.cl.Close()
	if e := k.err.Load(); e != nil {
		return *e
	}
	return err
}
