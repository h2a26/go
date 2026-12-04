# S-01 — Device Connection Plane

| | |
|---|---|
| Status | Planned |
| Gates | [ADR-0001](../adr/0001-device-connection-plane.md) (HTTP/3 device gateway, Kafka both ways) |
| Also measures | [Gateway TSD](../04-tsd/device-gateway-push-router.md) §6 sizing; NFR §2 offer delivery and location freshness; NFR §8 battery and data; threat model TM-11 per-IP limits; cost model QUIC CPU |
| Team | 2 backend, 1 Android, 1 iOS · 5 weeks |
| Depends on | S-00 item 2 (NLB QUIC passthrough in ap-southeast-5) |

## 1. Questions
1. How often is UDP/QUIC reachable on Maxis, CelcomDigi, U Mobile, Unifi Mobile and common Wi-Fi (malls, condos,
   cafés), and does the HTTP/2 fallback always take over?
2. Is HTTP/3 measurably better than HTTP/2 for offer delivery and reconnect time on lossy, moving connections?
3. Does NLB QUIC passthrough keep a migrating connection on the same pod?
4. How many connections and pings per second does one gateway pod carry, and at what CPU cost?
5. At 2× Year 3 load, are location freshness and offer delivery within NFR §2?
6. Does a rolling restart of all gateways lose offers or overwhelm anything?
7. Do connect-kotlin (Cronet) and connect-swift (URLSession) streaming work over HTTP/3 and fall back cleanly?
8. Battery and data use of an online driver app (NFR §8).
9. How fast do FCM high-priority and APNs time-sensitive wake-ups reach a backgrounded app on the phone brands
   common in Malaysia, including those with aggressive battery managers?
10. Carrier-grade NAT: how many devices share one public IP, and how long do UDP mappings live? (Sets the per-IP
    limits in the gateway TSD §3.2 and checks the 15 s keep-alive.)
11. Does the Kafka break-glass path work?

## 2. What gets built
- **Prototype gateway** in Go: `quic-go` HTTP/3 server and `net/http` HTTP/2 server with the same Connect handlers
  (`ReportLocations`, `Subscribe`, `Ack`, `Sync`), the connection-ID generator embedding `AWS_LBC_QUIC_SERVER_ID`,
  JWT check with a test JWKS, and pings to Kafka (gateway TSD §3).
- **Prototype push-router**: consumes `device.outbound.v1`, looks up the connection registry in Valkey, calls
  `Deliver` on the owning pod, falls back to a wake-up through a test FCM/APNs project.
- **Test app shell** (Android and iOS): signs in with a test token, holds the stream, reports GPS at 2 s / 4 s,
  shows offers with server-time countdown, acks, logs every event with monotonic and wall-clock times.
- **Load generator** (`/tools/devicesim`): Go clients speaking the same protocol over `quic-go` and HTTP/2, spread
  over at least 40 EC2 hosts with several secondary private IPs each (each host-IP pair stays under the gateway's
  per-IP caps of 2,000 connections and 200 handshakes/s per pod, so the caps do not distort the scale test), with
  scripted impairment through `tc netem`. The flood test (§3.2) deliberately uses few IPs to exercise the caps.
- **Minimal back end**: MSK (3 brokers), `valkey-geo` and `valkey-edge`, a stub dispatcher that emits offers at a
  configured rate, and a stub geo indexer that writes the hot state (enough to measure freshness end to end).

## 3. Method

### 3.1 Field tests in the Klang Valley (weeks 2–4)
- 2 phones per carrier (one mid-range Android of a popular local brand, one Samsung) plus 2 iPhones on two carriers.
- Routes: KLCC and Bukit Bintang (dense), SMART Tunnel and the LRT/MRT underground stretches (tunnels), Mid Valley
  and Sunway Pyramid basements (car parks), Federal Highway and DUKE (speed and handovers), Wi-Fi at 5 malls.
- Each run records: protocol negotiated, handshake time, fallback events, reconnect time after loss, offer delivery
  latency, pings lost or delayed, battery and data per hour.
- NAT probe: the app reports its public IP and port at intervals; the server records how many devices share an IP
  and when UDP mappings change (probes at 15, 30, 60, 120 s idle).
- Wake-up probe: server sends a wake-up every 10 minutes while the app is backgrounded or the screen is off for
  1–2 h, on Xiaomi, Oppo, Vivo, Samsung and iPhone; with and without the app's battery-optimisation exemption.

### 3.2 Lab tests in AWS (weeks 2–5)

| Test | Set-up | Measure |
|---|---|---|
| Impairment comparison | 5,000 simulated devices; profiles: clean, 5% loss, 300 ms jitter, IP change every 2 min, 30 s blackout | Offer delivery p50/p99, reconnect time, HTTP/3 vs HTTP/2 |
| Connection-ID routing | 10,000 devices changing source IP and port every 2 min | Share of migrated connections that stay on the same pod |
| Pod capacity | Step load on one pod: 2k → 20k connections, 2 s pings | CPU and memory per 1k connections; pings/s per vCPU; the knee |
| Scale | 150k connections, 35k pings/s, 300 offers/s, 20k tracking frames/s for 2 h | Freshness device → Valkey p99; offer delivery; Kafka and Valkey load |
| Rolling restart | Restart all gateway pods at scale with the drain procedure (gateway TSD §3.8) | Reconnect storm duration; offers lost (must be 0); peak handshakes/s |
| Break-glass | Turn MSK off for the ping path; set the flag | Time until pings reach Valkey directly; dispatch sees fresh drivers |
| Connection floods | 50k unauthenticated connection attempts from 100 IPs | Retry and per-IP caps engage; legitimate devices unaffected |

### 3.3 Battery and data (week 4)
- **Foreground:** 1-hour sessions online, screen on with the navigation hand-off app in front (typical driver use).
- **Background:** 1-hour sessions online with the screen off and the app backgrounded (driver waiting between trips).
- On three mid-range Androids and one iPhone; HTTP/3 vs HTTP/2. The pass line applies to the **drain attributed to
  our app** (Android Battery Historian per-app estimate, iOS Xcode energy log); total device drain is recorded for
  reference only, because the screen and the navigation app dominate it and would hide our share.

## 4. Pass / fail

| # | Criterion | Pass | Source |
|---|---|---|---|
| 1 | QUIC reachability | Measured per carrier and venue; HTTP/2 fallback succeeds in 100% of blocked cases within 3 s | ADR-0001 |
| 2 | HTTP/3 vs HTTP/2 under impairment | HTTP/3 better on p99 offer delivery and reconnect time; otherwise HTTP/3 stays optional (HTTP/2 default) | ADR-0001 |
| 3 | NLB connection-ID routing | 100% of migrated connections stay on their pod | ADR-0001 |
| 4 | Scale (150k connections, 35k pings/s) | Freshness p99 < 3 s; edge pool ≤ ~100 vCPU at this load (2× the Year 3 connections behind the cost model's ~48 vCPU); above that, the cost model is updated before ADR-0001 is accepted | ADR-0001, NFR §2, cost model |
| 5 | Offer delivery | p50 < 300 ms, p99 < 1.5 s on good networks; after a 30 s blackout 100% of unexpired offers shown via replay or `Sync()` | ADR-0001, NFR §2 |
| 6 | Rolling restart | 0 offers lost; reconnect storm absorbed in < 60 s | ADR-0001 |
| 7 | Battery | App-attributed drain ≤ 8% per hour on a mid-range Android, foreground and background | NFR §8 |
| 8 | Data | ≤ 5 MB per hour online, excluding map tiles | NFR §8 |
| 9 | Mobile clients | connect-kotlin over Cronet and connect-swift over URLSession stream correctly over HTTP/3 and HTTP/2 | ADR-0001 |
| 10 | Wake-ups | p95 < 5 s to a backgrounded app on each tested brand with the battery exemption granted | ADR-0001, notification TSD §5.3 |
| 11 | Break-glass | Pings reach Valkey directly within 10 s of the flag | NFR §1 |
| 12 | Floods | Legitimate devices keep p99 offer delivery < 1.5 s during the flood | Threat model TM-11 |
| 13 | Keep-alive | The 15 s keep-alive is shorter than the shortest UDP NAT mapping lifetime seen on any carrier (§3.1 NAT probe); otherwise the interval is lowered and criteria 7–8 re-measured | Gateway TSD §3.2 |

## 5. Decision rules
- **All pass** → ADR-0001 `Accepted`; gateway TSD §6 updated with measured pod size, per-IP limits and keep-alive.
- **2 fails (HTTP/3 not better)** → keep the design, but HTTP/2 is the default and HTTP/3 is used opportunistically.
- **1 shows reachability below 80% on any of the four carriers** → same as above.
- **3 fails, or NLB QUIC passthrough is missing (S-00)** → HTTP/2-only gateway behind the NLB on TCP (the rest of
  ADR-0001 stands); reopen only if HTTP/2 also fails 4–6.
- **4–6 fail on HTTP/2 as well, or the effort exceeds the estimate by 2×** → reopen ADR-0001 for Option B (MQTT 5).
- **10 fails on some brands** → the driver app onboarding must walk drivers through the battery exemption (driver
  FSD change) and dispatch relies more on connected drivers; measured miss rate goes into the dispatch simulation.

## 6. Outputs
- `s01-results.md`; `/tools/devicesim` kept as the load and connection-storm tool for the test strategy.
- Gateway pod size and node type for the cost model; per-IP limits and keep-alive for the gateway TSD.
- A per-carrier reachability table for the mobile teams.

## 7. Risks
- Field results depend on where and when we test; repeat the KL routes at peak and off-peak and on two weekdays.
- Phone OEM battery managers change with OS updates; keep the wake-up probe as a monthly check after launch.
