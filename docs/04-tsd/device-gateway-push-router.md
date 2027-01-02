# TSD — Device Gateway and Push Router (`device-gateway`, `push-router`)

| | |
|---|---|
| Status | Built, runs locally; what is missing is in §10. Transport details wait for spike S-01 |
| ADRs | 0001 (r2), 0003, 0005, 0013 |
| FSD | [Dispatch](../03-fsd/03-dispatch.md) DSP-BR-03, [Rider](../03-fsd/05-rider.md), [Driver](../03-fsd/06-driver.md) |
| Stores | `valkey-edge` (registry, inbox, sequences); Kafka |

## 1. Responsibilities
**device-gateway:** terminate HTTP/3 (QUIC) and HTTP/2 connections from apps; authenticate; accept location
reports and produce them to Kafka; hold `Subscribe` streams and write downstream frames; answer `Sync()`; report acks.
**push-router:** consume `device.outbound.v1`; give each message a per-user sequence; keep must-see messages in a
short inbox; deliver to the pod holding the user's stream; trigger wake-up pushes when the user is offline.
**Neither** holds business state. Both can be restarted at any time.

## 2. Device API (`rh.device.v1.DeviceService`, Connect protocol, Protobuf)

```proto
service DeviceService {
  rpc ReportLocations(ReportLocationsRequest) returns (ReportLocationsResponse);   // idempotent by seq
  rpc Subscribe(SubscribeRequest) returns (stream DeviceEnvelope);                 // server stream
  rpc Sync(SyncRequest) returns (SyncResponse);
  rpc Ack(AckRequest) returns (AckResponse);
}

message LocationPoint {
  uint64 seq = 1;              // per device, strictly increasing
  sint32 lat_e7 = 2;  sint32 lng_e7 = 3;
  uint32 accuracy_m = 4;  uint32 heading_deg = 5;  uint32 speed_dmps = 6;  // decimetres/s
  int64  recorded_at_ms = 7;   // device clock, informational
  bool   is_mock = 8;
}
message ReportLocationsRequest  { repeated LocationPoint points = 1; }            // 1..600 points
message ReportLocationsResponse { uint64 acked_up_to_seq = 1; uint32 next_interval_ms = 2; }

message SubscribeRequest { uint64 last_seq = 1; }
message DeviceEnvelope {
  string msg_id = 1;  uint64 seq = 2;  string type = 3;
  int64 server_time_ms = 4;  int64 expires_at_ms = 5;  bool requires_ack = 6;
  bytes payload = 7;           // typed message per `type`
  string traceparent = 8;      // producer's trace context; echoed on the answer (ADR-0014 D3)
}
message SyncResponse {
  int64 server_time_ms = 1;
  DriverState driver_state = 2;          // drivers only
  ActiveOffer active_offer = 3;          // drivers only, with remaining_ms
  TripView active_trip = 4;
}
message AckRequest { repeated string msg_ids = 1; }
```

- `next_interval_ms` lets the server tune ping rate (4 s available, 2 s on trip, 1 s near pickup) without an app release.
- `server_time_ms` lets the app compute clock offset; countdowns use server time (DSP-BR-03).

## 3. Gateway design

### 3.1 Listeners and transport
| Listener | Purpose |
|---|---|
| UDP 443 (QUIC, via NLB passthrough) | HTTP/3 with `quic-go` `http3.Server` |
| TCP 443 (via NLB) | HTTP/2 over TLS with `net/http` — same Connect handlers |
| internal gRPC 9443 | `GatewayInternal.Deliver` from push-router |

Responses carry `Alt-Svc: h3=":443"; ma=86400`. QUIC settings: idle timeout 30 s, keep-alive 15 s, max 4 concurrent
bidirectional streams per connection (we only need a few). Both listeners serve the same handlers; the local certificate is
self-signed. **Connection IDs** start with the server ID that the AWS Load Balancer Controller gives
(`AWS_LBC_QUIC_SERVER_ID`), then random bytes, 16 in all, so the NLB keeps a phone that changes its network on this pod. To
be verified in S-01 (question 1).

### 3.2 Authentication
Every request carries `Authorization: Bearer <JWT>`; verified locally via JWKS (`internal/authn`). A `Subscribe` stream is
closed with `unauthenticated` when its token expires (during declared incident grace, when the grace window ends — [identity
TSD](identity.md) §5.8); the app refreshes and resubscribes with `last_seq`. The gateway consumes
`identity.session.revoked.v1` and closes the affected streams immediately. Maximum stream lifetime 30 min (jittered) to
rebalance connections across pods. 0-RTT is accepted only for `ReportLocations`; anything else gets `425 Too Early`.
- Over 200 handshakes a second, a new QUIC connection must answer a Retry. TCP connections are capped at 2,000 per source IP
  (sized for networks where many phones share one address; threat model TM-11).
- Per device: 2 reports a second (burst 30), 1 `Sync` or `Subscribe` (burst 20), 5 acks (burst 50).

### 3.3 Connection registry (`valkey-edge`)
| Key | Content | TTL |
|---|---|---|
| `conn:{user_id}` | `pod, epoch, device_id, proto (h3/h2), since`; the epoch comes from the counter `cep:{user_id}` in the same script | 90 s, refreshed every 30 s |
| `dseq:{user_id}` | downstream sequence counter | 7 days |
| `inbox:{user_id}` | ZSet msg_id → seq; `inboxm:` the envelopes; `inboxc:` collapse key → msg_id, so a withdrawal replaces its offer and only the latest `TripUpdated` waits | per message `expires_at` |
| `last:{user_id}` | Hash: collapse key → its latest envelope (e.g. driver position) | 60 s |

One active stream per user: a new `Subscribe` sets `conn` with a higher epoch and tells the old pod to close its stream
(`GatewayInternalService.Disconnect`); that pod also notices at its next refresh.

### 3.4 ReportLocations
1. Validate: caller is a driver; 1–600 points; coordinates inside Malaysia bounding box + 50 km; accuracy ≤ 200 m kept,
   worse flagged.
2. Drop points with `seq ≤ last acked seq` for this device (cached in-process, authoritative check in the indexer).
3. Produce each point to `location.driver.ping.v1` (key `driver_id`, headers: `ce_*`, `traceparent`, `gw_received_at`,
   `device_id`, `proto`). Wait for broker acks.
4. Respond `acked_up_to_seq` = highest contiguous seq produced, and the next interval: 2 s during a trip, else 4 s. On
   produce failure → `unavailable`; the app keeps its points.

### 3.5 Subscribe
On open: register `conn`; send the inbox entries after `last_seq` that have not expired, and the collapsible ones; then live
frames from `Deliver`. Each stream has room for 64 frames; a phone that is too slow loses the stream (`slow`) and connects
again.

### 3.6 Sync
Asks with a 500 ms deadline: `trip.GetActiveTrip`, and for drivers `dispatch.GetActiveOffer` and
`driver-supply.GetOnlineStatus`. The state is `ON_TRIP` with an active trip, `OFFERED` with an open offer, `AVAILABLE` when
online, else `OFFLINE`. If a part fails, the answer has the rest and says what is stale; the app retries.

### 3.7 Ack
Remove acked msg_ids from the inbox; for offers, produce `rh.device.v1.DeliveryAcked{user_id, msg_id, offer_id,
delivered_at_ms}` to `device.delivery.acked.v1` (key `user_id`), which dispatch uses to start the 15 s countdown
(dispatch TSD §5.4). `delivered_at_ms` = the time the gateway wrote the frame that was acked. Dispatch counts only
the first ack of the offer's own driver. `offer_id` is `OfferCreated.offer_id` from the frame's payload; the
envelope's `traceparent` lets the app's accept continue the booking trace.

### 3.8 Draining on deploy
SIGTERM → not ready → close each stream with a `reconnect-after-ms` hint spread over `GATEWAY_DRAIN_SPREAD` → wait up to
`GATEWAY_DRAIN_WAIT` → close the listeners, with at most 5 s for clients that have vanished.

## 4. Push router design

### 4.1 Message policy by type
| Type | Producer | Must-see (inbox, ack) | Collapse | TTL | Wake-up if offline |
|---|---|---|---|---|---|
| `OfferCreated` | dispatch | Yes | — | until hard cap | Yes, high priority |
| `OfferWithdrawn` | dispatch | Yes (replaces offer) | per offer | 60 s | No |
| `TripUpdated` | trip | Yes | per trip (latest state) | 10 min | Yes for assignment, arrival, cancellation |
| `DriverPosition` | location | No | per trip | 10 s | No |
| `RideCheckPrompted` | trust-safety | Yes | — | until the answer is due | Always, once push exists |
| `ShiftEnded` | driver-supply | Yes | latest | 10 min | No: notification sends its own |
| `Notice`, `ChatMessage` | notification (not built) | Yes | — | 24 h, 1 h | Yes |

The producer names the collapse key (`pos:<trip_id>` for `DriverPosition`); the router fills in a missing one (`offer:<id>`,
`trip:<id>`) and caps how long each type lives.

### 4.2 Pipeline per message
1. Consume `device.outbound.v1` (24 partitions, key `user_id` → per-user ordering).
2. `INCR dseq:{user}` → envelope `seq`; must-see → inbox; collapsible → `last:`. A record that Kafka delivers twice gets a
   second seq; the app drops a `msg_id` it has seen.
3. `GET conn:{user}` → if present call `Deliver(pod, epoch, envelope)`: batched per pod (≤ 5 ms), one call under way per
   pod, so a user's frames keep their order.
4. Not connected, or `Deliver` returns not-connected, or no ack within 2 s for must-see → a wake-up, at most one per user in
   10 s. **Today it is only logged and counted**: notification, which would send the push, is not built.
5. Commit offset after steps 2–3 (delivery is best effort; the inbox and `Sync()` are the safety net).

## 5. Failure modes
| Failure | Behaviour |
|---|---|
| Gateway pod crash | Streams drop; apps reconnect (likely to another pod); inbox replay + `Sync()` |
| `valkey-edge` shard failover | Registry/inbox briefly unavailable → router treats users as offline → wake-up + `Sync()` on reconnect |
| Push-router lag | Alert on delivery p99 > 1.5 s; autoscale up to 24 consumers |
| Kafka produce failure on pings | `unavailable` to app; app buffers up to 10 min |
| UDP blocked | App uses TCP 443 / HTTP/2 automatically |
| NLB CID routing not honoured | Migration fails → fast reconnect with resumption (degraded but correct) |

## 6. SLOs and capacity
- 150k concurrent streams design point; ~35k pings/s headroom; ~10k downstream frames/s.
- Gateway: size pods for ~10k connections each in S-01 → ~15–20 pods at design point on network-optimised Graviton.
- Push-router: 3–6 pods.
- Offer delivery (router consume → frame written) p99 < 100 ms; ReportLocations p99 < 150 ms server-side.

## 7. Observability
Gateway: `rh_gateway_streams_opened_total`, `rh_gateway_stream_closes_total{reason}`, `rh_gateway_frames_total`,
`rh_gateway_frame_delay_seconds`, `rh_gateway_points_total`. Router: `rh_push_messages_total`, `rh_push_delivery_seconds`,
`rh_push_wakeups_total{type,reason,result}`. To do with S-01: handshakes, 0-RTT share, migrations, QUIC round-trip time and
loss, qlog samples without payloads.

## 8. Security and privacy
Location payloads are never logged. Only push-router may call the gateway's internal API. Limits per device and source
address are in §3.2. In production: certificates from cert-manager; the apps pin the key of the intermediate CA and a backup
key.

## 9. Testing
Built: both transports with real QUIC and TLS, order across reconnects and pods, replacement of a stream, revoked sessions,
drain, slow phones. `tools/deviceapp` is a rider or driver phone on the command line; `tools/devicesim` makes many. To do:
150k connections with loss, and a rolling restart under load (S-01).

## 10. Built and not built
Built: everything above. `device-gateway serve` (apps on `:9700` UDP and TCP, internal `:9702`, admin `:9701`) and
`push-router serve` (admin `:9801`); both share `internal/edge`. They refuse to start outside `ENV=local` until the AWS
phase.

| Not built | Needs |
|---|---|
| Wake-up pushes | notification and FCM |
| Writing pings around Kafka (break-glass, ADR-0001) | AWS phase |
| Closing a connection that stays silent for 5 s, a cap per address for QUIC, QUIC metrics, qlog | S-01 |
| 1 s pings near the pickup | A measured need: battery against precision |

## 11. Open questions
1. Exact connection-ID format for NLB QUIC passthrough and its behaviour when the server ID changes on pod restart.
2. Whether to fold driver-bff mutations (accept, arrived) into the device connection to save a connection on drivers' phones.
