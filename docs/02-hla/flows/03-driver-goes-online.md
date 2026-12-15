# Flow 3 — Driver goes online

Sign-in → device connection → eligibility → available → pings make the driver visible to dispatch.
Refs: ADR-0001, 0004, 0013; REG-02; context map §2 (driver state writers).

```mermaid
sequenceDiagram
  autonumber
  participant DA as Driver app
  participant DB as driver-bff
  participant ID as identity
  participant NOT as notification
  participant GW as device-gateway
  participant VE as valkey-edge
  participant DS as driver-supply
  participant KYC as KYC vendor
  participant TS as trust-safety
  participant VG as valkey-geo
  participant K as Kafka
  participant LOC as location

  opt No valid session
    DA->>DB: POST /v1/auth/otp (phone, device attestation)
    DB->>ID: StartOtp
    ID->>NOT: send OTP via WhatsApp or SMS
    DA->>DB: POST /v1/auth/verify (code)
    DB->>ID: VerifyOtp
    ID-->>DA: access JWT 15 min + device-bound refresh token
  end

  DA->>GW: connect over HTTP/3 (JWT), Subscribe(last_seq)
  GW->>GW: verify JWT via JWKS
  GW->>VE: register conn - device to pod, epoch
  DA->>GW: Sync()
  GW-->>DA: state offline, no active offer or trip

  DA->>DB: POST /v1/driver/online (vehicle_id)
  DB->>DS: GoOnline
  DS->>DS: check PSV, EVP, insurance not expired, not suspended
  opt Selfie check due
    DS-->>DA: step-up required
    DA->>DS: selfie (via driver-bff)
    DS->>KYC: liveness + face match
    KYC-->>DS: pass
  end
  DS->>TS: CheckRisk(device integrity, mock-location flags)
  TS-->>DS: allow
  Note over DS: tier_mask = service types the driver holds, has not switched off, and the vehicle qualifies for (SVC-BR-04, FR-06); none = VEHICLE_NOT_ELIGIBLE
  DS->>VG: CAS offline to available, with tier_mask and cash_ok
  Note over DS: online session row + outbox DriverWentOnline
  DS-->>DB: online
  DB-->>DA: online - start foreground service

  loop every 4 s while available
    DA->>GW: ReportLocations(point, seq)
    GW->>K: location.driver.ping.v1
    K->>LOC: geo indexer updates drv hash and H3 cell
  end
  Note over LOC,VG: driver is a dispatch candidate once a ping is fresh (under 15 s)
```

## Going offline
- Tap *Go offline* while available → `driver-supply` CAS `available → offline`, outbox `DriverWentOffline`.
- While on a trip → the request is recorded as pending; `location` applies it when `TripCompleted` arrives (context map §2).
- No ping for 5 minutes → `driver-supply` sets offline and notifies the driver.

## Failure handling
| Situation | Behaviour |
|---|---|
| The driver holds no service type with this vehicle, or has switched all of them off | `GoOnline` refused with `VEHICLE_NOT_ELIGIBLE`; the service types screen shows each failing rule |
| A document expired overnight | `GoOnline` refused with a specific reason; `DocumentExpiring` events warn 30/7/1 days ahead |
| KYC vendor down when selfie due | Per DRV-BR-10: random checks skipped, one 24 h grace for a due check, no fallback for a new device ([driver-supply TSD](../../04-tsd/driver-supply.md) §5.5) |
| Device attestation fails | Online refused; case opened in trust-safety |
| Gateway unreachable over UDP | App falls back to HTTP/2 over TCP automatically (ADR-0001) |

## As built (2026-12-15)
`make e2e` runs "driver signs up and onboards", "ops approves the documents" and "driver passes liveness and goes
online", then reads and switches the driver's service types. Stand-ins: liveness (`SUPPLY_DEV_LIVENESS`) and
`CheckRisk` (allows everyone) until the vendor and trust-safety exist. When a driver's held types change while online
(a switch, a vehicle change, the weekly re-assessment), driver-supply updates `tier_mask` at once and publishes
`DriverAttributesChanged` and `ServiceTypesChanged`.
