// Command pingsend sends one driver's location pings to location.driver.ping.v1 the way
// the device gateway does (gateway TSD §3.4): key driver_id, a LocationPing payload,
// CloudEvents and gw_received_at headers, and a traceparent, so the location service can
// be driven on a laptop before the gateway exists. The driver moves in a straight line.
//
//	pingsend -driver <id> -from 3.1580,101.7120 -to 3.1578,101.7119 -n 5 -every 1s
//
// Each run continues the seq from -seq (default: the current time in ms, so later runs
// are always newer). It prints the last seq sent, which trip.CompleteTrip wants as
// final_seq.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	"github.com/h2a26/go/internal/kafkax"
)

func main() {
	driver := flag.String("driver", "", "driver ID (required)")
	device := flag.String("device", "pingsend", "device ID")
	from := flag.String("from", "3.1580,101.7120", "start lat,lng")
	to := flag.String("to", "", "end lat,lng (default: stay at -from)")
	n := flag.Int("n", 1, "number of pings")
	every := flag.Duration("every", time.Second, "interval between pings")
	seq := flag.Uint64("seq", uint64(time.Now().UnixMilli()), "seq of the first ping")
	mock := flag.Bool("mock", false, "mark the points as mock locations")
	brokers := flag.String("brokers", "localhost:9092", "Kafka brokers, comma-separated")
	flag.Parse()
	if *driver == "" || *n < 1 {
		flag.Usage()
		log.Fatal("pingsend: -driver and -n >= 1 are required")
	}
	a, err := latLng(*from)
	if err != nil {
		log.Fatal(err)
	}
	b := a
	if *to != "" {
		if b, err = latLng(*to); err != nil {
			log.Fatal(err)
		}
	}
	ctx := context.Background()
	cl, err := kafkax.NewProducer(ctx, kafkax.Config{Brokers: strings.Split(*brokers, ","), ClientID: "pingsend"})
	if err != nil {
		log.Fatal(err)
	}
	defer cl.Close()

	for i := range *n {
		f := 0.0
		if *n > 1 {
			f = float64(i) / float64(*n-1)
		}
		now := time.Now()
		pt := &devicev1.LocationPoint{Seq: *seq + uint64(i), LatE7: e7(a[0] + f*(b[0]-a[0])), LngE7: e7(a[1] + f*(b[1]-a[1])),
			AccuracyM: 6, HeadingDeg: 90, SpeedDmps: 80, RecordedAtMs: now.UnixMilli(), IsMock: *mock}
		v, _ := proto.Marshal(&locationv1.LocationPing{DriverId: *driver, DeviceId: *device, Point: pt, GwReceivedAtMs: now.UnixMilli(), Proto: "pingsend"})
		rec := &kgo.Record{Topic: "location.driver.ping.v1", Key: []byte(*driver), Value: v, Partition: kafkax.AutoPartition}
		kafkax.SetCloudEvent(rec, uuid.NewString(), "rh.location.v1.LocationPing", "device-gateway", now) // as the gateway (TM-22 producer check)
		kafkax.SetHeader(rec, "gw_received_at", strconv.FormatInt(now.UnixMilli(), 10))
		kafkax.SetHeader(rec, "device_id", *device)
		kafkax.SetHeader(rec, "proto", "pingsend")
		// A sampled trace per ping, as the gateway starts one per ReportLocations call.
		var tid trace.TraceID
		var sid trace.SpanID
		u, s := uuid.New(), uuid.New()
		copy(tid[:], u[:])
		copy(sid[:], s[:8])
		kafkax.SetHeader(rec, "traceparent", fmt.Sprintf("00-%s-%s-01", tid, sid))
		if err := cl.ProduceSync(ctx, rec).FirstErr(); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("seq=%d trace_id=%s\n", pt.Seq, tid)
		if i < *n-1 {
			time.Sleep(*every)
		}
	}
}

func latLng(s string) ([2]float64, error) {
	p := strings.Split(s, ",")
	if len(p) != 2 {
		return [2]float64{}, fmt.Errorf("pingsend: %q is not lat,lng", s)
	}
	lat, err1 := strconv.ParseFloat(strings.TrimSpace(p[0]), 64)
	lng, err2 := strconv.ParseFloat(strings.TrimSpace(p[1]), 64)
	if err1 != nil || err2 != nil {
		return [2]float64{}, fmt.Errorf("pingsend: %q is not lat,lng", s)
	}
	return [2]float64{lat, lng}, nil
}

func e7(deg float64) int32 { return int32(math.Round(deg * 1e7)) }
