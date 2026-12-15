# Flow 4 — Connection loss mid-offer

A driver enters a tunnel (or lift, or basement) while an offer is on its way. This flow shows why offers are not
lost and why stale offers are never accepted.
Refs: ADR-0001 (inbox, `Sync()`, connection migration), ADR-0004 (CAS TTL), ADR-0009 (offer expiry); NFR §8.

## Timers

| Timer | Value | Owner |
|---|---|---|
| Offer countdown shown to driver | 15 s from delivery, hard cap 20 s from creation (DSP-BR-03); app shows server-provided remaining time, not device clock | dispatch |
| Accept grace | +2 s after expiry, only if the offer is still `OFFERED` | dispatch |
| Valkey offer lock TTL | 25 s (hard cap + grace + margin) | dispatch / valkey-geo |
| Inbox entry TTL | until the hard cap (t = 20 s) | push-router |
| QUIC idle timeout | 30 s, keep-alive PING every 15 s | device-gateway |

```mermaid
sequenceDiagram
  autonumber
  participant DSP as dispatch
  participant PR as push-router
  participant VE as valkey-edge
  participant GWA as gateway pod A
  participant GWB as gateway pod B
  participant NOT as notification
  participant DA as Driver app
  participant DB as driver-bff

  Note over DA: t = -1 s driver enters tunnel
  DSP->>PR: t = 0 OfferCreated via Kafka (hard cap t = 20)
  PR->>VE: lookup conn - pod A, and store offer in inbox (TTL to t = 20)
  PR->>GWA: Deliver(frame)
  GWA--xDA: frame sent, no ack (no signal)

  alt Case A - signal back within the QUIC idle timeout, same or new IP
    Note over GWA,DA: QUIC retransmits - NLB routes by connection ID so a new IP still reaches pod A
    GWA->>DA: frame delivered
    DA->>GWA: Ack - inbox entry removed
  else Case B - connection lost, driver back at t = 8 s
    PR->>NOT: no ack after 2 s - FCM/APNs high-priority wake-up
    DA->>GWB: reconnect (0-RTT or 1-RTT resumption), Subscribe(last_seq)
    GWB->>VE: register conn on pod B, read inbox
    GWB->>DA: replay OfferCreated, 12 s remaining (delivered at t = 8, capped at t = 20)
    DA->>GWB: Sync() - confirms active offer
    DA->>DB: accept at t = 12 s
    DB->>DSP: AcceptOffer - valid, continue as in Flow 1
  else Case C - driver back at t = 25 s
    Note over VE: inbox entry expired at t = 20
    DA->>GWB: reconnect, Subscribe, Sync()
    GWB-->>DA: no active offer
    Note over DA: app shows "You missed an offer"
    Note over DSP: offer closed at t = 22 (cap + grace), next driver offered
  end
```

## Edge cases

| Case | Outcome |
|---|---|
| Offer delivered at t = 0; driver taps accept at t = 14.8 s, request arrives at t = 15.6 s | Accepted: within 2 s grace and offer still `OFFERED` |
| Accept arrives at t = 17.5 s | Rejected `offer_expired`; app clears the offer |
| Frame delivered twice (retransmit + inbox replay) | App dedupes by `msg_id` |
| Driver accepted, but the response was lost in the tunnel | App retries with the same `Idempotency-Key`; gets the original result; `Sync()` shows the trip |
| Offer withdrawn (rider cancelled) while driver offline | `OfferWithdrawn` replaces the inbox entry; `Sync()` shows nothing pending |
| Gateway pod A crashes | Connections reset; apps reconnect to other pods; registry entries for pod A expire; behaves like Case B |

**Principle:** messages are hints, state is truth. Every case ends with `Sync()` agreeing with the server.

## As built (2026-12-15)
Not in `make e2e`. The pieces are tested on their own: inbox replay and withdrawal replacing an offer (push-router
`TestWithdrawalReplacesOffer`, device-gateway `TestSubscribeReplayLiveAckReplace`), a newer connection replacing an
older one (`TestAddReplacesOlderAndRefusesStale`), and idempotent accept retries (`TestIdempotentReplay`). A tunnel
on a real carrier network is spike S-01.
