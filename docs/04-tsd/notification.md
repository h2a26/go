# TSD — Notification (`notification`)

| | |
|---|---|
| Status | **Not built: this page is the design.** Vendors are not chosen (SMS ×2, WhatsApp, masked calls); adapters keep the design neutral. Until then codes come from `adapters/devotp`, pages to the safety team go to a log and wake-ups are only counted |
| FSD | [Rider](../03-fsd/05-rider.md) (masked contact, receipts), [Driver](../03-fsd/06-driver.md) (reminders, broadcasts), [Safety](../03-fsd/07-safety.md) (SOS contacts, chat), [Ops console](../03-fsd/08-ops-console.md) (broadcasts) |
| ADRs | 0001 (wake-ups), 0013 (OTP channels), 0017 (callers), 0018 (parameters) |
| Stores | Aurora `platform`, schema `notification` (role and schema exist in the local stack); `valkey-edge` (dedupe, rate limits, call-session lookups); SES, FCM, APNs, SMS, WhatsApp and CPaaS vendors |

## 1. Responsibilities
**Does:** wake-up pushes for the connection plane; OTP delivery for identity; user-visible notifications (push, SMS,
WhatsApp, email, in-app `Notice`); templates in Bahasa Malaysia, English and Chinese; channel preferences and marketing
consent; masked voice calls and in-app chat between rider and driver; ops broadcasts; delivery log; provider failover;
push-token registry. **Does not:** decide *when* something business-relevant happens (the owning service emits an event or
calls `Send`), deliver live trip data (device connection plane), or store OTP codes (identity).

## 2. API (`rh.notify.v1.NotificationService`, gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `SendWakeup(user_id, type, priority, collapse_key)` | push-router | FCM/APNs only; no content beyond "open the app" (ADR-0001) |
| `SendOtp(challenge_id, phone, code, channel_pref, lang)` | identity | OTP lane (§5.2); returns `ACCEPTED` fast; failover inside notification |
| `Send(user_id, template_id, params, policy, dedupe_key)` | services without an event to hang it on | `policy`: channel order and whether marketing consent is needed |
| `RegisterPushToken(user_id, device_id, platform, token)` / `Unregister` | BFFs | One token per device |
| `GetPreferences` / `SetPreferences` | BFFs | Marketing opt-in mirrors identity consent |
| `SendChatMessage(trip_id, sender, text or quick_reply_id)` / `ListChat(trip_id)` | BFFs | §5.4 |
| `StartCall(trip_id, caller)` | BFFs, ops-bff (safety dial-out) | Returns a proxy number or an in-app VoIP session (§5.5) |
| `CreateBroadcast(city, area?, segment, template_id, schedule)` | ops-bff | OPS-FR-10; approval for > 10k recipients |

`ErrorInfo.reason`: `CHAT_CLOSED`, `CALL_WINDOW_EXPIRED`, `NO_CHANNEL`, `TEMPLATE_NOT_FOUND`, `RATE_LIMITED`.

Provider webhooks (delivery receipts, inbound WhatsApp, call events): `POST /webhooks/{provider}` through ALB + WAF
with signature checks — same pattern as payments.

## 3. Data model

```sql
CREATE TABLE push_tokens (user_id uuid NOT NULL, device_id text NOT NULL, platform text NOT NULL,
  token text NOT NULL, updated_at timestamptz NOT NULL, PRIMARY KEY (user_id, device_id));
CREATE UNIQUE INDEX push_tokens_token ON push_tokens (token);
  -- registering a token deletes any other row holding it, so a device that changes user stops getting the old user's pushes

CREATE TABLE templates (
  id text NOT NULL, version int NOT NULL, channel text NOT NULL,   -- PUSH | SMS | WHATSAPP | EMAIL | NOTICE
  lang text NOT NULL, body text NOT NULL, provider_template_ref text,  -- WhatsApp approved template name
  category text NOT NULL,                                          -- OTP | TRANSACTIONAL | SAFETY | MARKETING
  state text NOT NULL, PRIMARY KEY (id, version, channel, lang)
);

CREATE TABLE preferences (user_id uuid PRIMARY KEY, lang text NOT NULL, marketing_opt_in boolean NOT NULL DEFAULT false,
  channels jsonb NOT NULL DEFAULT '{}', email_enc bytea, updated_at timestamptz NOT NULL);

CREATE TABLE deliveries (                          -- also the work queue (§5.1); partitioned monthly by id (UUIDv7), kept 90 days
  id uuid PRIMARY KEY, lane text NOT NULL, user_id uuid, template_id text, channel text NOT NULL, provider text,
  dedupe_key text, state text NOT NULL,            -- QUEUED | SENDING | SENT | DELIVERED | FAILED | FAILED_OVER
  payload_enc bytea,                               -- render params (an OTP code included), KMS envelope; set to NULL at a final state
  not_before timestamptz NOT NULL, attempts smallint NOT NULL DEFAULT 0,
  provider_ref text, cost_micro bigint, created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL
);
CREATE INDEX deliveries_queue ON deliveries (lane, not_before) WHERE state = 'QUEUED';
CREATE TABLE delivery_dedupe (dedupe_key text PRIMARY KEY, delivery_id uuid NOT NULL, created_at timestamptz NOT NULL);
  -- rows older than 7 days deleted daily (far beyond any consumer redelivery)

CREATE TABLE chat_messages (                       -- P1, encrypted at rest; a case copies what it needs (SAF-BR-13); routine retention is SAF open question 4
  trip_id uuid NOT NULL, seq int NOT NULL, sender_role text NOT NULL,
  body_original text NOT NULL,                     -- kept for safety review only
  body_delivered text NOT NULL,                    -- what the other party saw (redacted when needed)
  redacted boolean NOT NULL DEFAULT false, sent_at timestamptz NOT NULL, PRIMARY KEY (trip_id, seq)
);
CREATE TABLE call_sessions (trip_id uuid PRIMARY KEY, proxy_number text, provider_ref text,
  rider_id uuid NOT NULL, driver_id uuid NOT NULL, expires_at timestamptz NOT NULL);
  -- driver re-assignment (DriverAssigned again for the trip) replaces driver_id and the proxy mapping
CREATE TABLE call_logs (id uuid PRIMARY KEY, trip_id uuid NOT NULL, caller_role text NOT NULL,
  started_at timestamptz, duration_s int, result text);          -- metadata only; no recordings at MVP
CREATE TABLE broadcasts (id uuid PRIMARY KEY, spec jsonb NOT NULL, state text NOT NULL,
  created_by text NOT NULL, approved_by text, scheduled_at timestamptz, sent_count int);
-- plus outbox, processed_events (conventions §4)
```

`valkey-edge`: `ntf:rl:{user}:{category}` (per-user caps), `ntf:wake:{user}` (1 wake-up per 10 s, push-router TSD §4.2),
`proxy:{number}:{caller_phone_bidx}` → trip (inbound call routing).

## 4. Events

| Consumes | Group | Sends |
|---|---|---|
| `trip.trip.lifecycle.v1` `DriverAssigned`, `DriverUnassigned`, `TripCompleted`, `TripCancelled` | `ntf-trip` | Opens chat/call session at assignment; `DriverUnassigned` closes that driver's access; closes at end + `RID-P-03`; cancellation notice |
| `trip.trip.lifecycle.v1` `FareFinalized` | `ntf-receipt` | Email receipt when the rider has an email (RID-FR-24) |
| `payment.charge.lifecycle.v1` `ChargeFailed{stage=FINAL}`, `Refunded` | `ntf-pay` | Action required; refund confirmation to the rider (with the voucher when `destination = VOUCHER`); when `liable_party = DRIVER`, a notice to the driver with the reason, evidence link and appeal path (PAY-BR-15) |
| `payment.payout.lifecycle.v1` `PayoutSettled`, `PayoutFailed` | `ntf-pay` | Driver payout notices |
| `supply.driver.status.v1` `DocumentExpiring`, `DriverSuspended`, `DriverWentOffline{NO_SIGNAL}`, `DriverQualityFlagged` | `ntf-supply` | Reminders (30/7/1 days), reasons and appeal links (DRV-BR-08) |
| `safety.case.lifecycle.v1` `SosRaised` | `ntf-safety` | SMS with the share link to the user's emergency contacts (SAF-FR-03), critical lane; contacts from `identity.GetContactPoints(purpose=SOS)` |
| `safety.sos.fallback.v1` `SosRaised` | `ntf-sos-fallback` | Only written when trust-safety is unreachable: page the safety on-call through the paging tool's API and send the emergency-contact SMS (no share link yet) |
| `identity.account.lifecycle.v1` `ConsentChanged`, `AccountDeleted` | `ntf-identity` | Update preferences; delete tokens, chat ownership pseudonymised |

| Produces | Topic | Notes |
|---|---|---|
| `Notice`, `ChatMessage` | `device.outbound.v1` | In-app delivery through push-router |
| `NotificationDelivered/Failed` | `notify.delivery.v1` (new, key `user_id`) | Lake (cost and delivery analytics) only |

## 5. Key algorithms

### 5.1 Lanes (isolation)
Three worker pools with separate queues and concurrency, so one cannot starve another. The queue is the
`deliveries` table: a send inserts a `QUEUED` row with its `lane`, and each pool claims its own lane's rows with
`SELECT … FOR UPDATE SKIP LOCKED` (polling every 100 ms on `critical`, 1 s otherwise). Retries reset `not_before`
with backoff. At the volumes in §7 Postgres is enough, and the row is the delivery log as well.
**Wake-ups are the exception:** `SendWakeup` calls FCM/APNs inline on the critical pool (deadline 1 s) and writes its
delivery row afterwards, because the offer window leaves no time for queueing.

| Lane | Traffic | Target |
|---|---|---|
| `critical` | OTP, SOS contacts, wake-ups | p99 < 3 s to provider |
| `transactional` | receipts, payment and document notices, chat pushes | p99 < 30 s |
| `bulk` | broadcasts, marketing (consent required) | throttled to provider limits |

### 5.2 OTP delivery (identity TSD §5.1)
`SendOtp` writes a delivery row and returns `ACCEPTED`. Worker: channel by preference and risk (WhatsApp
authentication template or SMS) → provider A → on error or **no delivery receipt within 10 s** → provider B (or the
other channel if allowed) with `FAILED_OVER` on the first row. The code travels only inside `payload_enc`, which is
cleared when the delivery reaches a final state and in any case after the OTP lifetime (`IDN-P-01`); it never reaches
logs. Per-hour cost is summed into identity's spend alarm.

### 5.3 Wake-ups (ADR-0001)
- FCM high-priority data message (Android); APNs `time-sensitive` alert for offers and trip changes, background push
  for others (iOS throttles silent pushes, so offers must be visible alerts).
- Payload: type and `collapse_key` only — never offer or trip details; the app opens its connection and calls `Sync()`.
- Invalid-token responses delete the token; the next app start registers a new one.

### 5.4 In-app chat (RID-FR-19, SAF-FR-06)
- Open from `DriverAssigned` until trip end + `RID-P-03`. Message → `chat_messages` (seq per trip, one transaction)
  → outbox `ChatMessage` to the other party on `device.outbound.v1` (must-see, wake-up).
- Quick replies (templated, translated per recipient language) for common driver messages ("I've arrived", "Stuck in
  traffic").
- Phone numbers, emails and payment handles in free text are redacted before delivery to keep contact on the platform
  (`body_delivered` redacted, `redacted=true`; `body_original` readable only in safety review through ops-bff).
- Only the trip's current rider and current driver may send or read; a re-assigned driver loses access at once.

### 5.5 Masked calls (RID-BR-03)
CPaaS number pool with Malaysian numbers. `StartCall` → session per trip with a proxy number; the CPaaS asks our
webhook who the caller is (`proxy:{number}:{caller_bidx}`) and bridges to the other party.
- Allocation picks a pool number that is not currently mapped for **either** party's phone, so the same proxy number
  never leads one person to two trips; both phones come from `identity.GetContactPoints` and only their blind indexes
  are kept (Valkey mapping with the session's expiry).
- At bridge time the callee's number is fetched again from identity and handed to the CPaaS for that call only. Window: assignment until
trip end + `RID-P-03`. Safety agents dial out through the same bridge (SAF-BR-09). In-app VoIP is an option behind the
same API if pool cost is high. No recordings at MVP (SAF-FR-10 is Later).

### 5.6 Send pipeline (all lanes)
1. Dedupe on `dedupe_key` (event ID + template) — consumers are at-least-once.
2. Category rules: marketing needs opt-in; quiet hours 22:00–08:00 for marketing only; per-user caps.
3. Render template in the user's language; fall back to English.
4. Channel order per policy (e.g. receipts: email; payout notices: in-app `Notice` → push); stop at first success.
5. Record delivery; update on provider receipt webhooks.

## 6. Failure modes

| Failure | Behaviour |
|---|---|
| FCM or APNs down | Wake-ups fail; offers still reach connected apps and reach others on reconnect via inbox and `Sync()` (F1) |
| SMS provider A down | Failover to B per message; circuit breaker opens after 20% errors in 1 min |
| WhatsApp BSP down | OTP falls back to SMS where the risk policy allows |
| All OTP channels down | identity sign-ins fail; sessions unaffected (identity TSD §6) |
| CPaaS down | Calls unavailable; chat still works; app explains |
| identity down | SMS needing a phone lookup wait in the queue and retry; OTP unaffected (identity sends the phone); SOS-contact SMS retried every 10 s and Safety on-call paged after 60 s |
| SES down | Receipts queue and retry; receipts are always in the app anyway |

## 7. SLOs, capacity and scaling
- Wake-ups ~50/s peak; OTP 20/s normal, 200/s on app-update days; transactional ~100/s; chat ~200 msg/s at peak.
- 3 pods min per lane (critical lane pinned with reserved capacity), HPA on queue depth.

## 8. Configuration
Templates, channel policies, quiet hours, per-user caps and provider weights are versioned config (Ops and Legal
approve new marketing templates). The FSD parameter used is `RID-P-03` (owned by the rider FSD, read here).

## 9. Observability
`rh_notify_sent_total{lane,channel,provider,result}`, `rh_notify_latency_seconds{lane}`, `rh_notify_failover_total`,
`rh_notify_cost_micro_total{channel}`, `rh_notify_chat_redactions_total`, `rh_notify_invalid_tokens_total`.
Alerts: critical-lane p99 > 5 s; OTP delivery ratio < 90%; any SOS-contact send failure (page Safety on-call).

## 10. Security and privacy
- Phone numbers come from identity (`SendOtp` arguments or `GetContactPoints`) over mTLS for each send and are not
  stored here; email is stored encrypted in `preferences`; logs carry delivery IDs only.
- Chat is P1, encrypted at rest; ops reads through ops-bff with audit.
- Vendor credentials in Secrets Manager; webhook signatures verified; provider IP allowlists where offered.

## 11. Testing
- Provider sandbox suites per adapter; failover drill (A returns errors, then times out without receipts).
- Lane isolation load test: a 100k broadcast does not move critical-lane p99.
- Redaction test corpus (Malaysian phone formats, emails, bank numbers, DuitNow IDs).
- Shared-device test: user B signs in on user A's phone; A's wake-ups and notices no longer reach that device.

## 12. Open questions
1. Vendor selection: two SMS providers, WhatsApp BSP, CPaaS with Malaysian number masking — an ADR is warranted once
   chosen (the HLA catalog flagged this).
2. Routine chat and call-metadata retention (SAF open question 4, REG-03). Chat a safety case needs is copied into the
   case and kept per SAF-BR-13; trust-safety reads it with `ListChat` and a `ListCalls(trip_id)` to be added here.
3. In-app VoIP vs proxy numbers for masked calls (cost and call quality on mobile data).

## 13. Build readiness (checked against the conventions, 2026-12-15)

Not built. Stand-ins today: push-router's `LogWaker` logs the wake-up it would send, and identity's `devotp` sends no
OTP (a fixed code locally). Before code, in the docs-first order:
1. **Vendors** (SMS ×2, WhatsApp BSP, CPaaS) are not chosen; the first build can use FCM/APNs and a local stand-in
   adapter for each channel, so the decision does not block the service.
2. **Contracts to write:** `rh.notify.v1` (service and `notify.delivery.v1`), an entry for `notify.delivery.v1` in
   `internal/rpcpolicy.EventProducers`, and notification added as a producer of `device.outbound.v1`.
3. **Caller allowlists:** `SendWakeup` (push-router), `SendOtp` (identity), the BFF and ops-bff RPCs in §2, in
   `internal/rpcpolicy`; notification as a caller of `identity.GetContactPoints` (not built in identity yet).
4. **Configuration:** templates, channel policies, quiet hours and caps are "versioned config" in §8; under the
   conventions that means `internal/params` sets (four-eyes for marketing templates), with its `param_sets` migration.
5. **Dependencies not built elsewhere:** `payment.payout.lifecycle.v1`, the `safety.*` topics, and driver-supply's
   `DriverQualityFlagged` (`DocumentExpiring` exists); the first slice is wake-ups, OTP and trip notices.
