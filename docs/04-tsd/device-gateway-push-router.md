# TSD — Device Gateway and Push Router (`device-gateway`, `push-router`)

| | |
|---|---|
| Status | Draft — transport details validated by spike S-01; built locally (§10) |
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
bidirectional streams per connection (we only need a few), Retry tokens switched on when handshake rate exceeds a threshold.
**Connection IDs** come from a custom `quic-go` connection-ID generator that embeds the server ID the AWS Load Balancer
Controller injects (`AWS_LBC_QUIC_SERVER_ID`), so the NLB keeps a migrating client on this pod. Exact encoding per AWS
documentation, verified in S-01.

### 3.2 Authentication
Every request carries `Authorization: Bearer <JWT>`; verified locally via JWKS (`internal/authn`). A `Subscribe` stream is
closed with `unauthenticated` when its token expires (during declared incident grace, when the grace window ends —
[identity TSD](identity.md) §5.8); the app refreshes and resubscribes with `last_seq`. The gateway consumes
`identity.session.revoked.v1` and closes the affected streams immediately. Maximum
stream lifetime 30 min (jittered) to rebalance connections across pods. 0-RTT is accepted only for `ReportLocations`.
- A connection that has not sent an authenticated request within 5 s is closed.
- Per source IP: at most 2,000 concurrent connections and 200 handshakes/s per pod (limits sized for carrier-grade
  NAT, where many phones share one IP); excess handshakes get QUIC Retry, then refusal (threat model TM-11).

### 3.3 Connection registry (`valkey-edge`)
| Key | Content | TTL |
|---|---|---|
| `conn:{user_id}` | `pod, epoch, device_id, proto (h3/h2), since` | 90 s, refreshed every 30 s |
| `dseq:{user_id}` | downstream sequence counter | 7 days |
| `inbox:{user_id}` | ZSet msg_id → seq; `inboxm:{user_id}` hash msg_id → envelope | per message `expires_at` |
| `last:{user_id}:{collapse_key}` | latest collapsible envelope (e.g. driver position) | 60 s |

One active stream per user: a new `Subscribe` sets `conn` with a higher epoch; the pod holding the older epoch closes it.

### 3.4 ReportLocations
1. Validate: caller is a driver; 1–600 points; coordinates inside Malaysia bounding box + 50 km; accuracy ≤ 200 m kept,
   worse flagged; per-device rate limit.
2. Drop points with `seq ≤ last acked seq` for this device (cached in-process, authoritative check in the indexer).
3. Produce each point to `location.driver.ping.v1` (key `driver_id`, headers: `ce_*`, `traceparent`, `gw_received_at`,
   `device_id`, `proto`). Wait for broker acks.
4. Respond `acked_up_to_seq` = highest contiguous seq produced. On produce failure → `unavailable`; app keeps buffering.
5. Break-glass mode (flag): call `ping_update.lua` on `valkey-geo` directly instead of Kafka (ADR-0001).

### 3.5 Subscribe
On open: register `conn`; send `inbox` entries with `seq > last_seq` and unexpired, plus `last:*` collapsible entries;
then stream live frames from `Deliver`. Write timeouts: if a frame can't be written in 5 s, close the stream (app reconnects).

### 3.6 Sync
Fan-out with a 500 ms deadline: `trip.GetActiveTrip(user)`, and for drivers `dispatch.GetActiveOffer(driver)` and
driver state from `location`/`driver-supply`. Partial failures return what is known plus `stale=true` flags; the app retries.

### 3.7 Ack
Remove acked msg_ids from the inbox; for offers, produce `rh.device.v1.DeliveryAcked{user_id, msg_id, offer_id,
delivered_at_ms}` to `device.delivery.acked.v1` (key `user_id`), which dispatch uses to start the 15 s countdown
(dispatch TSD §5.4). `delivered_at_ms` = the time the gateway wrote the frame that was acked. Dispatch counts only
the first ack of the offer's own driver. `offer_id` is `OfferCreated.offer_id` from the frame's payload; the
envelope's `traceparent` lets the app's accept continue the booking trace.

### 3.8 Draining on deploy
SIGTERM → readiness false (NLB stops new flows after deregistration delay) → send HTTP/3 GOAWAY → close each stream
with a `reconnect_after_ms` hint spread over 0–60 s → exit after 75 s or when no streams remain.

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
| `Notice` | notification, payments | Yes | — | 24 h | Configurable |
| `ChatMessage` | notification | Yes | — | 1 h | Yes |

The producer names the collapse key in `OutboundMessage.collapse_key` (`pos:<trip_id>` for `DriverPosition`, whose
payload is `rh.device.v1.DriverPosition`); it is the `{collapse_key}` of `last:{user_id}:{collapse_key}`.

### 4.2 Pipeline per message
1. Consume `device.outbound.v1` (24 partitions, key `user_id` → per-user ordering).
2. `INCR dseq:{user}` → envelope `seq`; must-see → inbox; collapsible → `last:` key.
3. `GET conn:{user}` → if present call `Deliver(pod, epoch, envelope)` (batched per pod, ≤ 5 ms linger).
4. Not connected, or `Deliver` returns not-connected, or no ack within 2 s for must-see → `notification.SendWakeup(user, type)`
   (rate-limited per user: 1 per 10 s).
5. Commit offset after steps 2–3 (delivery is best effort; the inbox and `Sync()` are the safety net).

## 5. Failure modes
| Failure | Behaviour |
|---|---|
| Gateway pod crash | Streams drop; apps reconnect (likely to another pod); inbox replay + `Sync()` |
| `valkey-edge` shard failover | Registry/inbox briefly unavailable → router treats users as offline → wake-up + `Sync()` on reconnect |
| Push-router lag | Alert on delivery p99 > 1.5 s; autoscale up to 24 consumers |
| Kafka produce failure on pings | `unavailable` to app; app buffers up to 10 min; break-glass available |
| UDP blocked | App uses TCP 443 / HTTP/2 automatically |
| NLB CID routing not honoured | Migration fails → fast reconnect with resumption (degraded but correct) |

## 6. SLOs and capacity
- 150k concurrent streams design point; ~35k pings/s headroom; ~10k downstream frames/s.
- Gateway: size pods for ~10k connections each in S-01 → ~15–20 pods at design point on network-optimised Graviton.
- Push-router: 3–6 pods.
- Offer delivery (router consume → frame written) p99 < 100 ms; ReportLocations p99 < 150 ms server-side.

## 7. Observability
Per pod: connections by protocol (h3/h2), handshakes/s, 0-RTT share, migrations/s, QUIC RTT and loss histograms,
stream closes by reason, produce latency, frames delivered/dropped, inbox depth, wake-ups sent. qlog sampling at 0.1%
of connections (no payloads).

## 8. Security and privacy
TLS certificates via cert-manager, apps pin the SPKI of the intermediate CA plus a backup key. Per-device rate limits
on all RPCs. Location payloads never logged. Only push-router may call `GatewayInternal.Deliver` (Istio authorization).

## 9. Testing
- Device simulator (Go) speaking Connect over HTTP/3 and HTTP/2: 150k connections, `tc netem` loss/jitter, IP changes.
- Deploy drill: rolling restart under load; assert no lost offers and reconnect spread ≤ 60 s.
- Ordering test: per-user sequence strictly increasing across reconnects and pod moves.

## 10. Implementation status
Built in `services/device-gateway` (`device-gateway serve`; apps on `:9700` UDP and TCP, internal gRPC `:9702`, admin
`:9701`) and `services/push-router` (`push-router serve`; admin `:9801`), with the registry and inbox in
`internal/edge` shared by both:
- **Gateway transport:** HTTP/3 (`quic-go` `http3.Server` on a `quic.Transport` with `ListenEarly`) and HTTP/2 over
  TLS on the same port, both serving the Connect handler. QUIC settings and `Alt-Svc` as §3.1 (the advertised port is
  the listener's). 0-RTT requests other than `ReportLocations` get `425 Too Early`. Over 200 handshakes/s new QUIC
  connections must answer a Retry; TCP connections are capped at 2,000 per source IP. The connection-ID generator
  puts `AWS_LBC_QUIC_SERVER_ID` (hex) first, then 8+ random bytes, 16 bytes in all (open question 1). Locally the
  certificate is self-signed at start (`GATEWAY_TLS_CERT`/`_KEY` are required outside `ENV=local`,
  which both services refuse until the AWS phase).
- **Device API:** all four RPCs as §3.2–§3.7, tokens checked with `internal/authn` (JWKS and the session deny-list);
  role claims are identity's `driver`/`rider`. Sync derives `DriverState`: `ON_TRIP` with an active trip, `OFFERED`
  with an open offer, `AVAILABLE` when driver-supply says online, else `OFFLINE`; trip's new `GetActiveTrip` answers
  the trip part. The ping interval is 2 s while the latest `TripUpdated` this pod wrote or Sync read is
  `DRIVER_ASSIGNED`, `DRIVER_ARRIVED` or `ON_TRIP`, else 4 s. Streams close on replacement (`aborted`), revocation and
  token expiry (`unauthenticated`), maximum lifetime and drain (`unavailable` with `reconnect-after-ms`).
- **Push router:** consumer group `push-router` on `device.outbound.v1` runs §4.2 with the §4.1 policy table. The
  policy fills in a missing collapse key (`offer:<offer_id>` for offers and withdrawals, `trip:<trip_id>` for
  `TripUpdated`) and caps each type's expiry (an offer at 2 min). `Deliver` calls are batched per pod with a 5 ms
  linger (`PUSH_LINGER`), one call in flight per pod so a user's frames keep their order. A batch of one keeps the
  message's trace; a larger batch is a root span linked to every message's.
- **Local:** `make run-device-gateway`, `make run-push-router`; `tools/deviceapp` is a driver or rider app (stream,
  acks, location reports; frames printed as JSON lines without coordinates).

Deviations from the sections above:
- **Wake-ups are logged only** (`rh_push_wakeups_total{type,reason,result}` and an INFO line) until notification
  exists; the per-user limit (1 per 10 s) is `SET wk:{user} NX PX`.
- **Moving a stream between pods.** Each `Subscribe` takes its epoch from a per-user counter `cep:{user}` in the same
  script that rewrites `conn:{user}`; the new pod calls the old one's `GatewayInternalService.Disconnect(user, epoch)`,
  and the old pod also notices at its next 30 s refresh. `GatewayInternalService` (internal gRPC, `rh.device.v1`) is
  `Deliver` (index-aligned results) plus `Disconnect`.
- **Collapsible entries** are one hash `last:{user}` (field = collapse key, 60 s TTL), not a key per collapse key. A
  must-see envelope with a collapse key replaces the user's earlier one in the inbox (`inboxc:{user}` maps the key to
  the msg_id), so an `OfferWithdrawn` replaces its `OfferCreated` and only a trip's latest `TripUpdated` waits.
- **Write timeout.** Frames go through a 64-frame buffer per stream; a full buffer closes the stream as `slow`
  instead of a 5 s write deadline.
- **Redelivered records.** A record Kafka delivers twice gets a second seq; the app drops a `msg_id` it has seen.
- **Shutdown:** streams drain first (`GATEWAY_DRAIN_SPREAD`, then up to `GATEWAY_DRAIN_WAIT`), then the listeners get
  at most 5 s before they are closed, since a client that vanished holds an HTTP/3 shutdown until its idle timeout.
- **Not built:** break-glass mode (§3.4 step 5), the 5 s unauthenticated-connection timeout and per-IP limit for QUIC
  (only TCP is capped), 1 s pings near pickup, per-device rate limits on `Subscribe`/`Ack` (`ReportLocations` and
  `Sync` have token buckets, off by default), qlog, and the QUIC metrics of §7.

## 11. Open questions
1. Exact connection-ID format for NLB QUIC passthrough and its behaviour when the server ID changes on pod restart.
2. Whether to fold driver-bff mutations (accept, arrived) into the device connection to save a connection on drivers' phones.
