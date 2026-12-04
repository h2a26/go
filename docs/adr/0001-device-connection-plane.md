# ADR-0001: Device connection plane — HTTP/3 device gateway with Kafka as the spine

| | |
|---|---|
| Status | **Proposed** — revision 2; transport details confirmed by spike S-01 |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Mobile lead, Platform lead |
| Related | NFR §1–2, §8; capacity §3.1–3.2; ADR-0002 (billing traces), ADR-0003 (topics), ADR-0004 (geo indexer), ADR-0005 (why internal stays HTTP/2), ADR-0006 (BFF edge), ADR-0013 (tokens) |

**Revision history**
- r1 (2026-12-02): leaned MQTT 5; location ingest wrote Valkey directly *and* Kafka (dual write).
- **r2 (2026-12-02): Kafka becomes the only path between edge and backend in both directions; transport becomes
  HTTP/3 (QUIC) with HTTP/2 fallback; MQTT moves to rejected/fallback.** Reasons in "What changed and why".

## Context and problem statement

Driver and rider apps need a **long-lived, two-way** channel:
- **Up:** location pings, ~17.5k/s at peak from 50k drivers (capacity §3.1).
- **Down:** dispatch offers (~150/s, latency-critical), trip-state changes, driver position to riders on a trip (~10k/s).

The network is hostile: SMART Tunnel and other KL tunnels, multi-level highways, basement car parks, constant
cell handoffs, and phones switching between Wi-Fi and 4G/5G. NFR §8 requires an active offer or trip to survive a
30 s disconnect. Android background limits mean the driver app runs a foreground service while online.

## What changed and why

### 1. Kafka "properly": the spine, not a side channel
r1 had ingest workers write Valkey **and** Kafka. That is a dual write: the two can disagree, there is no single
ordered history per driver, and the hot index cannot be rebuilt by replay. r2 makes **Kafka the only path**:

- **Up:** gateway → `location.driver.ping.v1` → consumers (geo indexer → Valkey, trace store, traffic model, surge, lake).
- **Down:** services → `device.outbound.v1` → push router → the gateway pod holding the device's connection.

The edge becomes a thin protocol adapter that holds connections but no business state.

What Kafka is still **not** used for: talking to devices. Kafka has no mobile clients, cannot authorise 50k+
individual device principals, and its partitions and consumer groups cannot address one specific phone. Something
must hold the connection and route to it — that is the gateway plus push router below.

### 2. HTTP/3 where the network is hostile, and only there
QUIC (the transport under HTTP/3) solves exactly our mobile problems:

| Problem on KL roads | TCP + TLS (HTTP/2) | QUIC (HTTP/3) |
|---|---|---|
| Phone changes IP (cell handoff, Wi-Fi ↔ 4G) | Connection dies; new TCP + TLS handshake | **Connection migration**: same connection continues on the new path |
| Packet loss on weak signal | One lost packet stalls every stream on the connection (head-of-line blocking) | Only the affected stream waits |
| Reconnect after a tunnel | 2–3 round trips before the first byte | 1 round trip, or 0 with resumption |
| Many small requests | Cheap after setup, but stalls on loss | Cheap and independent |

Inside the VPC none of these problems exist, so internal traffic stays on HTTP/2 gRPC (ADR-0005).

### 3. Why MQTT is no longer the lead option
- MQTT's main advantage was broker-held persistent sessions. With Kafka in both directions and **state sync on
  reconnect** (below), we no longer need the broker to queue messages.
- EMQX, the broker with MQTT-over-QUIC, moved to the Business Source License from v5.9, and multi-node clusters
  need a licence file. The open-licence brokers don't offer QUIC.
- MQTT brings a second contract and ACL system outside our Buf/Protobuf toolchain.

## Decision drivers
1. Offers and trip state survive disconnects; no lost or stale state shown to users.
2. Location freshness p99 < 3 s end to end; offer delivery p50 < 300 ms (NFR §2).
3. One ordered, replayable history per driver; no dual writes.
4. Single contract toolchain (Buf/Protobuf) from phone to backend.
5. Battery and data budgets (NFR §8); cost at ~0.6B pings/day; licence-safe components.

## Considered options

| Option | Verdict |
|---|---|
| **A. Go device gateway, Connect protocol over HTTP/3 (HTTP/2 fallback), Kafka both ways, push router** | **Chosen** |
| B. MQTT 5 broker (TCP), Kafka bridge | Fallback if A fails S-01; licence review required |
| C. MQTT over QUIC (EMQX) | Rejected: QUIC tied to one vendor's BSL-licensed broker |
| D. gRPC bidi streams over HTTP/3 | Rejected: grpc-go has no supported HTTP/3 transport |
| E. AWS IoT Core | Rejected: per-message pricing at ~0.6B pings/day |
| F. HTTPS polling + FCM/APNs | Rejected as primary; FCM/APNs kept as wake-up fallback |

## Decision

### Topology

```mermaid
flowchart LR
  subgraph Phones
    D[Driver app<br/>Cronet / URLSession]
    R[Rider app on a trip]
  end
  NLB[AWS NLB<br/>QUIC passthrough + TCP 443]
  GW[Device gateway pods - Go<br/>quic-go HTTP/3 + HTTP/2<br/>connect-go]
  REG[(Valkey<br/>conn registry + short inbox)]
  KUP[(Kafka<br/>location.driver.ping.v1)]
  KDN[(Kafka<br/>device.outbound.v1)]
  GI[Geo indexer]
  V[(Valkey + H3<br/>hot geo state)]
  OTHER[Trace store, traffic model,<br/>surge, trip tracking, lake]
  PR[Push router - Go]
  SVC[Dispatch, Trip, ...<br/>via outbox]
  FCM[FCM / APNs wake-up]

  D & R <--> NLB <--> GW
  GW -- produce pings --> KUP
  KUP --> GI --> V
  KUP --> OTHER
  SVC --> KDN
  OTHER -- driver position for rider --> KDN
  KDN --> PR
  PR -- lookup device --> REG
  PR -- gRPC Deliver --> GW
  PR -. device offline .-> FCM
  GW -- register connection --> REG
```

### Transport
- **HTTP/3 over QUIC preferred, HTTP/2 over TCP fallback**, same API. Clients learn h3 via `Alt-Svc` (and a DNS
  HTTPS record where supported) and race QUIC against TCP, so networks that block UDP fall back automatically.
- **Apps:** Android uses **Cronet** (HTTP/3, connection migration); iOS uses **URLSession** (native HTTP/3).
- **Load balancer:** AWS NLB with **QUIC passthrough** (launched Nov 2025). The NLB routes by QUIC connection ID,
  so a migrating phone stays on the same gateway pod. The gateway pods must issue connection IDs that encode the
  server ID the AWS Load Balancer Controller injects (`AWS_LBC_QUIC_SERVER_ID`) — a custom connection-ID generator
  in quic-go. A TCP 443 listener on the same NLB serves the HTTP/2 fallback.
- **TLS** ends at the gateway (passthrough): certificates via cert-manager, public-key pinning in the apps.
- **0-RTT** accepted only for idempotent calls (`ReportLocations` is idempotent by sequence number); never for
  calls that change state.
- **Keep-alive:** QUIC PING every ~15 s while online, because mobile carriers often expire UDP NAT bindings sooner
  than TCP ones. Battery impact measured in S-01.
- **Abuse protection:** QUIC Retry (address validation) switched on under load; JWT checked on the first request;
  per-device rate limits. Shield Standard on the NLB. AWS WAF does not apply to this path.

### API (Connect protocol, Protobuf, Buf-managed)
Connect runs on plain HTTP, so it works over HTTP/3, HTTP/2 and HTTP/1.1. We need no bidirectional streams:
QUIC makes separate requests on one connection cheap.

| RPC | Type | Purpose |
|---|---|---|
| `ReportLocations(points[])` | Unary | Sends each new fix as it happens; sends a backlog in batches after a disconnect. Response returns the highest sequence number stored in Kafka, so the app can drop its buffer |
| `Subscribe(last_seq)` | Server stream | Downstream frames (`DeviceEnvelope{msg_id, seq, type, expires_at, payload}`) |
| `Sync()` | Unary | Returns authoritative current state: driver state, active offer, active trip |
| `Ack(msg_ids[])` | Unary | Confirms offers and other must-see messages |

### Upstream path (pings)
1. The app records a fix (4 s available, 2 s on trip, 1 s near pickup) and sends it right away. A per-request cost
   this low is an HTTP/3 benefit; batching is only for backlog.
2. The app keeps up to 10 minutes of points while offline and uploads them on reconnect. That gives map matching
   complete traces for billing (ADR-0002 D5).
3. The gateway produces to `location.driver.ping.v1` (key `driver_id`, idempotent producer, `acks=all`,
   `linger.ms≈5`), then acknowledges the app.
4. The geo indexer consumes in order per driver and updates Valkey (ADR-0004), dropping any point whose
   sequence number is not newer. Backlog points still reach the trace store and traffic model but never move the
   driver backwards in the live index.

Expected freshness: ~40 ms half round trip + ~10 ms Kafka + ~10 ms indexer + 1 ms Valkey, so roughly
**60–150 ms** on a good link. That leaves wide headroom under the 3 s p99.

### Downstream path (offers, trip events, tracking)
1. Services publish to `device.outbound.v1` keyed by recipient. Messages tied to a database change (offers,
   trip events) go through the **outbox** (ADR-0003); the relay is woken by Postgres `LISTEN/NOTIFY` to keep
   added latency to milliseconds.
2. **Push router** (consumer group) looks up `conn:{user_id}` in Valkey (gateway pod, connection epoch) and
   calls `Deliver` on that pod over gRPC. The pod writes the frame onto the device's `Subscribe` stream.
3. **Offline or between connections:** must-see messages go to a short inbox (`inbox:{user_id}`, capped list,
   TTL = message expiry) and offers also send an FCM/APNs high-priority wake-up.
4. **On reconnect:** `Subscribe(last_seq)` replays the inbox, then the app calls `Sync()`.
   **Messages are hints; state is truth.** If a message was missed, `Sync()` still shows the right offer or trip
   state. This is what lets us drop broker-side persistent sessions.

Why a router and not gateways consuming Kafka directly: an L4 load balancer can't put a device on the gateway that
owns its Kafka partition, and having every gateway read every partition scales with gateways × messages.

Offer latency budget (p50): outbox ~10 ms + Kafka ~10 ms + router ~2 ms + 4G delivery ~50–150 ms
≈ **100–200 ms**, within the 300 ms NFR.

### Kafka is now a tier-0 dependency
The booking path depends on MSK the same way it depends on Aurora: 3 AZs, replication factor 3,
`min.insync.replicas=2`. During a Kafka outage:
- Apps keep buffering points, so no trace data is lost; the live index goes stale.
- Dispatch skips drivers whose last ping is older than 15 s, so new bookings degrade.
- A **break-glass flag** lets gateways write pings straight to Valkey. It is off by default and exercised in
  quarterly game days so it still works when needed.

NFR §1 is updated to match.

### Gateway operations
- Gateway pods are stateless apart from live connections. They register in Valkey on connect and deregister on close.
- **Deploys:** HTTP/3 GOAWAY, NLB deregistration delay, and app reconnect with jitter, so 50k reconnects spread over
  ~60 s.
- **Observability:** per-connection RTT, loss, migration count and h3/h2 share as metrics; qlog sampling for
  debugging.
- **Riders** connect only during an active trip. The home screen uses cached viewport snapshots over the BFF
  (ADR-0006).

## Consequences

**Positive**
- One ordered, replayable history per driver. Valkey can be rebuilt by replay, and consumers can be added without
  touching the edge.
- Connections survive handoffs and Wi-Fi/4G switches (connection migration), with faster recovery from tunnels.
- Protobuf/Buf contracts from phone to database; no third-party broker or licence exposure.
- Complete trip traces from the app-side buffer improve billing accuracy.

**Negative / risks**
- We build and own the gateway, push router and connection registry. The scope is bounded by "state sync on
  reconnect", but this is still real work.
- Kafka becomes tier-0 for the booking path.
- QUIC costs more CPU per byte than kernel TCP/TLS; gateway pods need sizing in S-01.
- Some networks block or throttle UDP; the HTTP/2 fallback must be as well tested as the main path.
- NLB QUIC passthrough is new: its connection-ID format and edge cases must be validated.

## Validation — spike S-01 (pass/fail)

| Criterion | Pass |
|---|---|
| UDP/QUIC reachability on Maxis, CelcomDigi, U Mobile, Unifi Mobile and common Wi-Fi | Measured; HTTP/2 fallback works automatically on 100% of blocked cases |
| QUIC vs. HTTP/2 under `tc netem` (5% loss, 300 ms jitter, IP change every 2 min) | HTTP/3 shows better p99 offer delivery and reconnect time; else keep h3 optional |
| NLB connection-ID routing | 100% of migrated connections stay on the same pod |
| 150k connections, 35k pings/s (2× peak) | Freshness device → Valkey p99 < 3 s; gateway CPU within budget |
| Offer delivery | p50 < 300 ms, p99 < 1.5 s; after a 30 s blackout, 100% of unexpired offers shown via replay or `Sync()` |
| Rolling restart of gateways | No offer lost; reconnect storm absorbed in < 60 s |
| Battery (driver app, 1 h online, 15 s keep-alive, mid-range Android) | ≤ 8% |
| Mobile clients | connect-kotlin over Cronet and connect-swift over URLSession work with streaming |
| Kafka break-glass | Flag on → pings reach Valkey directly within 10 s |

**Reopen this ADR if:** QUIC reachability on Malaysian carriers is poor, NLB QUIC passthrough is unavailable in
ap-southeast-5, or gateway/router effort exceeds the spike estimate by 2×. In that case use Option B (MQTT 5 over TCP).
