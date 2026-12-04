// Command deviceapp is one driver or rider app against the real device gateway, for local
// runs: it holds the Subscribe stream (reconnecting as the gateway asks), prints each frame
// as a JSON line, acks must-see frames, and for drivers reports locations at the interval
// the gateway returns.
//
//	deviceapp -target localhost:9700 -token-file driver.token -insecure -ack -report 3.1578,101.7119
//	deviceapp -target localhost:9700 -token-file rider.token -insecure -ack -proto h2
//
// Frames print without coordinates. An OfferCreated line carries the envelope's traceparent:
// send it with the accept to continue the booking trace.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/quic-go/quic-go/http3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/gen/rh/device/v1/devicev1connect"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
)

var out = struct {
	sync.Mutex
	enc *json.Encoder
}{enc: json.NewEncoder(os.Stdout)}

func emit(v map[string]any) {
	v["at"] = time.Now().Format("15:04:05.000")
	out.Lock()
	defer out.Unlock()
	_ = out.enc.Encode(v)
}

func main() {
	log.SetFlags(0)
	target := flag.String("target", "localhost:9700", "gateway host:port")
	tokenFile := flag.String("token-file", "", "file holding the access token")
	protoName := flag.String("proto", "h3", "h3 or h2")
	insecure := flag.Bool("insecure", false, "skip certificate checks (local self-signed gateway)")
	ack := flag.Bool("ack", true, "ack frames that require it")
	report := flag.String("report", "", "driver: report locations around lat,lng")
	doSync := flag.Bool("sync", true, "call Sync after each (re)connect")
	flag.Parse()
	tok, err := os.ReadFile(*tokenFile)
	if err != nil {
		log.Fatal("deviceapp: ", err)
	}
	token := strings.TrimSpace(string(tok))
	tlsConf := &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: *insecure} // -insecure: local only
	var rt http.RoundTripper
	if *protoName == "h3" {
		rt = &http3.Transport{TLSClientConfig: tlsConf}
	} else {
		rt = &http.Transport{TLSClientConfig: tlsConf, ForceAttemptHTTP2: true}
	}
	client := devicev1connect.NewDeviceServiceClient(&http.Client{Transport: rt}, "https://"+*target)
	auth := func(h http.Header) { h.Set("Authorization", "Bearer "+token) }
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	if *report != "" {
		lat, lng, err := parseLatLng(*report)
		if err != nil {
			log.Fatal("deviceapp: ", err)
		}
		go reportLoop(ctx, client, auth, lat, lng)
	}
	var last uint64
	for ctx.Err() == nil {
		if *doSync {
			req := connect.NewRequest(&devicev1.SyncRequest{})
			auth(req.Header())
			if res, err := client.Sync(ctx, req); err == nil {
				emit(map[string]any{"sync": json.RawMessage(protojson.Format(res.Msg))})
			} else {
				emit(map[string]any{"sync_error": err.Error()})
			}
		}
		req := connect.NewRequest(&devicev1.SubscribeRequest{LastSeq: last})
		auth(req.Header())
		st, err := client.Subscribe(ctx, req)
		if err == nil {
			emit(map[string]any{"subscribed": true, "last_seq": last, "proto": *protoName})
			for st.Receive() {
				e := st.Msg()
				last = max(last, e.GetSeq())
				frame(e)
				if *ack && e.GetRequiresAck() {
					a := connect.NewRequest(&devicev1.AckRequest{MsgIds: []string{e.GetMsgId()}})
					auth(a.Header())
					if _, err := client.Ack(ctx, a); err != nil {
						emit(map[string]any{"ack_error": err.Error(), "msg_id": e.GetMsgId()})
					} else {
						emit(map[string]any{"acked": e.GetMsgId()})
					}
				}
			}
			err = st.Err()
			_ = st.Close()
		}
		if ctx.Err() != nil {
			return
		}
		wait := time.Second
		var ce *connect.Error
		if errors.As(err, &ce) {
			if ms, perr := strconv.Atoi(ce.Meta().Get("reconnect-after-ms")); perr == nil {
				wait = time.Duration(ms) * time.Millisecond
			}
			if ce.Code() == connect.CodeUnauthenticated || ce.Code() == connect.CodeAborted {
				emit(map[string]any{"stream_end": ce.Error(), "final": true})
				return
			}
		}
		emit(map[string]any{"stream_end": fmt.Sprint(err), "reconnect_in_ms": wait.Milliseconds()})
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// frame prints an envelope with its payload decoded, leaving out coordinates.
func frame(e *devicev1.DeviceEnvelope) {
	v := map[string]any{"type": e.GetType(), "seq": e.GetSeq(), "msg_id": e.GetMsgId(), "requires_ack": e.GetRequiresAck(),
		"delay_ms": time.Now().UnixMilli() - e.GetServerTimeMs()}
	var p proto.Message
	switch e.GetType() {
	case "OfferCreated":
		p = &devicev1.OfferCreated{}
		v["traceparent"] = e.GetTraceparent()
	case "OfferWithdrawn":
		p = &devicev1.OfferWithdrawn{}
	case "TripUpdated":
		p = &tripv1.TripUpdated{}
	case "DriverPosition":
		var d devicev1.DriverPosition
		if proto.Unmarshal(e.GetPayload(), &d) == nil {
			v["payload"] = map[string]any{"trip_id": d.GetTripId(), "at_ms": d.GetAtMs()}
		}
	}
	if p != nil && proto.Unmarshal(e.GetPayload(), p) == nil {
		if o, ok := p.(*devicev1.OfferCreated); ok {
			o.PickupLatE7, o.PickupLngE7, o.DropoffAreaLatE7, o.DropoffAreaLngE7 = 0, 0, 0, 0
		}
		v["payload"] = json.RawMessage(protojson.Format(p))
	}
	emit(v)
}

func parseLatLng(s string) (float64, float64, error) {
	a, b, ok := strings.Cut(s, ",")
	lat, err1 := strconv.ParseFloat(strings.TrimSpace(a), 64)
	lng, err2 := strconv.ParseFloat(strings.TrimSpace(b), 64)
	if !ok || err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("want lat,lng, got %q", s)
	}
	return lat, lng, nil
}

// reportLoop sends one point per interval, drifting slightly so the driver looks alive.
func reportLoop(ctx context.Context, c devicev1connect.DeviceServiceClient, auth func(http.Header), lat, lng float64) {
	seq := uint64(time.Now().UnixMilli())
	interval := 4 * time.Second
	var pending []*devicev1.LocationPoint
	for i := 0; ctx.Err() == nil; i++ {
		seq++
		d := float64(i%10) * 0.00001
		pending = append(pending, &devicev1.LocationPoint{Seq: seq, LatE7: int32((lat + d) * 1e7), LngE7: int32((lng + d) * 1e7),
			AccuracyM: 5, RecordedAtMs: time.Now().UnixMilli()})
		req := connect.NewRequest(&devicev1.ReportLocationsRequest{Points: pending})
		auth(req.Header())
		res, err := c.ReportLocations(ctx, req)
		if err != nil {
			emit(map[string]any{"report_error": err.Error(), "buffered": len(pending)})
		} else {
			acked := res.Msg.GetAckedUpToSeq()
			n := 0
			for n < len(pending) && pending[n].GetSeq() <= acked {
				n++
			}
			pending = slices.Delete(pending, 0, n)
			if ms := res.Msg.GetNextIntervalMs(); ms > 0 && time.Duration(ms)*time.Millisecond != interval {
				interval = time.Duration(ms) * time.Millisecond
				emit(map[string]any{"report_interval_ms": ms})
			}
			emit(map[string]any{"reported": n, "acked_up_to": acked, "buffered": len(pending)})
		}
		select {
		case <-ctx.Done():
		case <-time.After(interval):
		}
	}
}
