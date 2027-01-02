# Flow 2 — Trip to payout

Pickup → start → tracking → complete → map-match → final fare → ledger → capture → payout.
Refs: ADR-0001, 0002 (D5 billing), 0008, 0012; NFR §2–3; REG-08.

```mermaid
sequenceDiagram
  autonumber
  participant DA as Driver app
  participant GW as device-gateway
  participant K as Kafka
  participant LOC as location
  participant DB as driver-bff
  participant TRP as trip
  participant MAPS as maps
  participant PRC as pricing
  participant LED as ledger
  participant PAY as payments
  participant RA as Rider app

  loop every 1-2 s while en route and on trip
    DA->>GW: ReportLocations(point, seq)
    GW->>K: location.driver.ping.v1
    K->>LOC: update geo index, append trace, tracking fan-out
    LOC->>K: DriverPosition to device.outbound
    K->>RA: via push-router and gateway
  end

  DA->>DB: POST arrived
  DB->>TRP: MarkArrived
  TRP->>LOC: GetPosition - must be within pickup geofence
  Note over TRP: ARRIVED, waiting-time clock starts, outbox events
  TRP-->>RA: driver has arrived (via device.outbound)

  DA->>DB: POST start (optional rider PIN)
  DB->>TRP: StartTrip
  Note over TRP: ON_TRIP, outbox TripStarted

  DA->>GW: flush any buffered points
  DA->>DB: POST complete (final_seq, final position)
  DB->>TRP: CompleteTrip
  TRP->>LOC: GetTrace(trip_id, until final_seq) - waits up to 3 s
  TRP->>MAPS: MatchTrace(points)
  MAPS-->>TRP: matched distance, duration, toll plazas, confidence
  TRP->>PRC: FinalizeFare(quote snapshot, actuals, waiting time, tolls)
  PRC-->>TRP: fare breakdown
  Note over TRP: state was COMPLETED_PENDING_FARE since CompleteTrip (TRP-BR-09). One transaction now - COMPLETED, final fare, delete driver_active_assignment, outbox TripCompleted + FareFinalized + receipts
  TRP-->>DB: fare summary
  DB-->>DA: trip summary and earnings

  par Driver state
    K->>LOC: TripCompleted - CAS on_trip to available, archive trace to S3
  and Ledger
    K->>LED: FareFinalized
    Note over LED: post completion journal, external_ref trip:ID:completion
  and Payment
    K->>PAY: FareFinalized
    alt Card or e-wallet
      PAY->>PAY: capture workflow (Temporal) against the pre-auth
      PAY->>K: ChargeCaptured
      K->>LED: post capture journal
    else Cash
      Note over PAY: nothing to capture - ledger already recorded commission receivable
    end
    PAY->>PAY: e-invoice workflow to LHDN where required
  end

  Note over PAY,LED: Daily payout schedule (Temporal)
  PAY->>LED: balances per driver - payable minus commission receivable
  PAY->>LED: post netting journal
  PAY->>PAY: payout via bank or PSP rail (DuitNow bulk)
  PAY->>K: PayoutSettled or PayoutFailed
  K->>LED: post payout journal
```

## Rules this flow relies on

| Rule | Where it is decided |
|---|---|
| Fare comes from the **map-matched** trace, never raw GPS; low matching confidence falls back to quoted route and flags for review | ADR-0002 D5 |
| Upfront fare is honoured unless route deviation, added stops or waiting time cross published thresholds | Pricing FSD (Phase 3), REG-10/11 |
| `CompleteTrip` waits for points up to `final_seq` so backlog from a tunnel is included | ADR-0001 upstream path |
| Ledger postings are idempotent by `external_ref`; trial balance always zero | ADR-0012 |
| Capture is idempotent by `trip_id`; a rider is charged at most once | NFR §3 invariant 4, ADR-0008 |
| Payout = payable − commission receivable; negative balance is debt, not stored value | ADR-0012, REG-04 |

## Latency
Fare finalisation after `CompleteTrip`: p50 1 s, p99 5 s (NFR §2) — dominated by map matching (S-02 measures it).
Ledger, capture and invoices are asynchronous and never delay the driver's or rider's trip summary.

## As built (2027-01-01)
`make e2e` covers the trip to the driver's earnings: "driver arrives, starts and completes", "the card is charged and
the driver earns", "a failed capture blocks the rider until paid". Bank accounts, daily payouts, refunds and
reconciliation are built too, on simulated rails (payments-ledger TSD §12). Not built: e-invoices, and a real PSP and bank.
