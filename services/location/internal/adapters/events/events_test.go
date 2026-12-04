package events

import (
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	"github.com/h2a26/go/internal/apperr"
)

func TestPingDecode(t *testing.T) {
	b, _ := proto.Marshal(&locationv1.LocationPing{DriverId: "d1", DeviceId: "dev", Point: &devicev1.LocationPoint{
		Seq: 7, LatE7: 31579000, LngE7: 1017116000, AccuracyM: 9, HeadingDeg: 180, SpeedDmps: 55, RecordedAtMs: 1000, IsMock: true}})
	// No gw_received_at_ms in the payload: the header gives it (fleetsim sends only the header).
	r := &kgo.Record{Value: b, Headers: []kgo.RecordHeader{{Key: "gw_received_at", Value: []byte("2000")}}}
	p, err := Ping(r)
	if err != nil {
		t.Fatal(err)
	}
	if p.DriverID != "d1" || p.DeviceID != "dev" || p.Seq != 7 || p.LatE7 != 31579000 || p.AccuracyM != 9 || !p.Mock ||
		!p.Received.Equal(time.UnixMilli(2000)) || !p.Recorded.Equal(time.UnixMilli(1000)) {
		t.Fatalf("decoded %+v", p)
	}
	if _, err := Ping(&kgo.Record{Value: []byte{0xff, 0xff}}); apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("garbage: %v", err)
	}
}
