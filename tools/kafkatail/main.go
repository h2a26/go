// Command kafkatail prints a topic's records as JSON lines, each payload decoded by its CloudEvents
// `ce_type` header through the generated protos (ADR-0003). Kafka UI shows these payloads as bytes,
// since one topic carries several message types; this is the readable view, for local use.
//
//	kafkatail -topic payment.charge.lifecycle.v1                  new records from now on
//	kafkatail -topic trip.trip.lifecycle.v1 -from-start -n 20     the first 20 records
//	kafkatail -topic location.driver.ping.v1 -locations           with coordinates (hidden by default)
//
// It reads without a consumer group, so it never moves a service's offsets. Coordinates (any
// rh.common.v1.LatLng, *_e7 fields, polylines and H3 cells) print as "[location]" unless -locations is
// given: they are personal data (conventions §8), even locally. Bytes nested in a payload (the device
// envelope's inner message) print as base64, undecoded.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	_ "github.com/h2a26/go/gen/rh/common/v1"
	_ "github.com/h2a26/go/gen/rh/device/v1"
	_ "github.com/h2a26/go/gen/rh/dispatch/v1"
	_ "github.com/h2a26/go/gen/rh/driversupply/v1"
	_ "github.com/h2a26/go/gen/rh/identity/v1"
	_ "github.com/h2a26/go/gen/rh/ledger/v1"
	_ "github.com/h2a26/go/gen/rh/location/v1"
	_ "github.com/h2a26/go/gen/rh/maps/v1"
	_ "github.com/h2a26/go/gen/rh/ops/v1"
	_ "github.com/h2a26/go/gen/rh/params/v1"
	_ "github.com/h2a26/go/gen/rh/payments/v1"
	_ "github.com/h2a26/go/gen/rh/pricing/v1"
	_ "github.com/h2a26/go/gen/rh/safety/v1"
	_ "github.com/h2a26/go/gen/rh/trip/v1"
)

const hidden = "[location]"

func main() {
	brokers := flag.String("brokers", "localhost:9092", "bootstrap brokers, comma-separated")
	topic := flag.String("topic", "", "topic to read (required)")
	fromStart := flag.Bool("from-start", false, "read from the oldest record instead of new ones only")
	n := flag.Int("n", 0, "stop after n records (0: run until interrupted)")
	locations := flag.Bool("locations", false, "print coordinates instead of hiding them")
	flag.Parse()
	if *topic == "" {
		flag.Usage()
		os.Exit(2)
	}
	offset := kgo.NewOffset().AtEnd()
	if *fromStart {
		offset = kgo.NewOffset().AtStart()
	}
	cl, err := kgo.NewClient(kgo.SeedBrokers(strings.Split(*brokers, ",")...),
		kgo.ConsumeTopics(*topic), kgo.ConsumeResetOffset(offset))
	if err != nil {
		fmt.Fprintln(os.Stderr, "kafkatail:", err)
		os.Exit(1)
	}
	defer cl.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	enc := json.NewEncoder(os.Stdout)
	seen := 0
	for {
		fs := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			return
		}
		for _, e := range fs.Errors() {
			fmt.Fprintf(os.Stderr, "kafkatail: %s[%d]: %v\n", e.Topic, e.Partition, e.Err)
			if strings.Contains(e.Err.Error(), "UNKNOWN_TOPIC") {
				os.Exit(1)
			}
		}
		for it := fs.RecordIter(); !it.Done(); {
			_ = enc.Encode(line(it.Next(), *locations))
			if seen++; *n > 0 && seen >= *n {
				return
			}
		}
	}
}

type out struct {
	Topic     string            `json:"topic"`
	Partition int32             `json:"partition"`
	Offset    int64             `json:"offset"`
	Time      string            `json:"time"`
	Key       string            `json:"key,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Payload   json.RawMessage   `json:"payload,omitempty"`
	Raw       []byte            `json:"raw,omitempty"` // when the type is unknown or the bytes do not parse
	Error     string            `json:"error,omitempty"`
}

func line(r *kgo.Record, locations bool) out {
	o := out{Topic: r.Topic, Partition: r.Partition, Offset: r.Offset,
		Time: r.Timestamp.UTC().Format(time.RFC3339Nano), Key: string(r.Key), Headers: map[string]string{}}
	typ := ""
	for _, h := range r.Headers {
		o.Headers[h.Key] = string(h.Value)
		if h.Key == "ce_type" {
			typ = string(h.Value)
		}
	}
	mt, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(typ))
	if err != nil {
		o.Raw, o.Error = r.Value, fmt.Sprintf("no generated message %q", typ)
		return o
	}
	m := mt.New().Interface()
	if err := proto.Unmarshal(r.Value, m); err != nil {
		o.Raw, o.Error = r.Value, "unmarshal: "+err.Error()
		return o
	}
	b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
	if err != nil {
		o.Error = err.Error()
		return o
	}
	if !locations {
		b = redact(b, m.ProtoReflect().Descriptor())
	}
	o.Payload = b
	return o
}

// redact replaces location fields in the JSON form of a message of type d.
func redact(b []byte, d protoreflect.MessageDescriptor) []byte {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return b
	}
	v = walk(v, d)
	out, err := json.Marshal(v)
	if err != nil {
		return b
	}
	return out
}

func walk(v any, d protoreflect.MessageDescriptor) any {
	obj, ok := v.(map[string]any)
	if !ok || d == nil {
		return v
	}
	for k, val := range obj {
		f := d.Fields().ByName(protoreflect.Name(k))
		if f == nil {
			continue
		}
		if isLocation(f) {
			obj[k] = hidden
			continue
		}
		if f.Kind() != protoreflect.MessageKind {
			continue
		}
		if f.IsMap() {
			continue
		}
		if list, ok := val.([]any); ok {
			for i := range list {
				list[i] = walk(list[i], f.Message())
			}
			continue
		}
		obj[k] = walk(val, f.Message())
	}
	return obj
}

func isLocation(f protoreflect.FieldDescriptor) bool {
	if f.Kind() == protoreflect.MessageKind && f.Message().FullName() == "rh.common.v1.LatLng" {
		return true
	}
	name := string(f.Name())
	switch {
	case strings.HasSuffix(name, "_e7"), strings.HasSuffix(name, "polyline"), strings.HasPrefix(name, "h3_"),
		name == "cell", name == "cells":
		return true
	}
	return false
}
