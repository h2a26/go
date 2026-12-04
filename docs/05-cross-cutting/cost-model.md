# Cost Model

| | |
|---|---|
| Status | **Deferred** (see [Phase 5 index](README.md)). Draft — list-price estimates (±40%); to be replaced by AWS Pricing Calculator figures for ap-southeast-5 and real vendor quotes |
| Last updated | 2026-12-03 |
| Inputs | [Capacity model](../01-requirements/capacity-model.md), [NFR §9](../01-requirements/nfr.md), [AWS deployment](../02-hla/aws-deployment.md), TSD §7 sections |

## 1. Method
- Monthly cost in **USD** for AWS and vendors; per-trip figures also in **RM at 4.5 per USD** (assumption).
- On-demand list prices from AWS and Google pricing pages, with a +10% allowance for ap-southeast-5 against
  Singapore and US prices where the Malaysia price was not checked. CloudFront and WAF request prices were checked
  (§8).
- Three stages from the capacity model:

| Stage | Trips / month | Peak online drivers | Peak app-open riders |
|---|---|---|---|
| Launch | 1.5 M | 5,000 | 20,000 |
| Year 1 | 9 M | 20,000 | 80,000 |
| Year 3 | 30 M | 50,000 | 200,000 |

- Payment processing fees are listed separately (§4): they are unit economics, not infrastructure.

## 2. Finding: the nearby-cars endpoint dominates infrastructure cost
As first designed, the rider home map polled `GET /v1/nearby-vehicles` every 5 s. CloudFront and WAF both charge
**per request**, and this endpoint is ~90% of all requests:

| Stage | Requests / month (daily average = 25% of peak rate) | CloudFront requests ($0.012 / 10k) | WAF ($0.60 / M) | Data out | Total |
|---|---|---|---|---|---|
| Launch | 2.6 B | $3.1k | $1.6k | $0.3k | **$5.0k** |
| Year 1 | 10.4 B | $12.4k | $6.2k | $1.2k | **$19.8k** |
| Year 3 | 25.9 B | $31.1k | $15.6k | $2.8k | **$49.5k** |

Left as first designed, this one endpoint would have been **about half of the Year 3 infrastructure bill**. Levers
(**L1 and L2 adopted on 2026-12-03**):

| # | Lever | Effect | Trade-off | Recommendation |
|---|---|---|---|---|
| L1 | **Adaptive polling:** every 5 s for the first 60 s the map is in front, then every 15 s; none while the app is in the background or the booking sheet is open | ~−60% requests | Car icons refresh less often on an idle map; the app animates movement between snapshots | **Adopted** — A9 and RID-FR-07 updated |
| L2 | **Separate CloudFront distribution without WAF** for this one path; a CloudFront Function rejects anything but a valid `cell` and `tier`; the origin accepts only that distribution's secret header | Removes the WAF line | Loses the per-IP scraping rule (bffs TSD §5.4). The data is anonymous, jittered and cached, so scraping reveals little (TM-08); a WAF ACL is attached by alarm if the path is flooded (TM-15) | **Adopted** — ADR-0006, bffs TSD §5.4 |
| L3 | CloudFront private pricing (volume commitment) | ~−20–30% on requests | 1-year commitment | Negotiate at Year 1 (assumed in §3 from Year 1) |
| L4 | Serve from the BFFs through the ALB, no CloudFront | ~$4–5k at Year 3 | 20k req/s (40k with headroom) on origin; loses edge absorption of spikes and DDoS | Keep as a fallback option, not planned |

With L1 + L2 (and L3 from Year 1) the endpoint costs **$1.4k / $5.5k / $10.5k** per month at the three stages.

## 3. Infrastructure by stage (USD per month, levers L1–L3 applied)

| Line | Launch | Year 1 | Year 3 | Basis |
|---|---|---|---|---|
| EKS compute (general, edge, Valhalla, system pools) | 3.1k | 4.6k | 9.5k | ~92 / 186 / 388 average vCPU on Graviton at ~$0.045 per vCPU-hour, including the one-AZ-loss headroom (DR doc §4); Compute Savings Plan (−25%) from Year 1 |
| Aurora PostgreSQL ×4 (I/O-Optimized, writer + reader) | 2.4k | 3.2k | 5.0k | r7g.large → r7g.2xlarge for `trip`; reserved instances from Year 1 |
| MSK (3 brokers, tiered storage, Connect sinks) | 0.8k | 0.9k | 1.7k | m7g.large → m7g.xlarge |
| ElastiCache for Valkey ×2 (3 shards × 2 nodes) | 1.2k | 1.5k | 2.5k | Valkey is ~20% cheaper than Redis OSS nodes |
| CloudFront + WAF (nearby cars + all other API) | 1.6k | 6.0k | 12.0k | §2, plus ~$0.2k / $0.5k / $1.5k for the rest of the API |
| Network: NAT, NLB, ALB, cross-AZ transfer | 0.5k | 1.2k | 2.8k | Cross-AZ Kafka replication dominates; rack-aware consumers reduce it |
| S3, lake, Athena | 0.2k | 0.8k | 1.0k | ~16 GB/day of traces and location history, lifecycle to Infrequent Access |
| Temporal Cloud | 0.8k | 2.5k | 5.3k | ~10 actions per cashless trip (authorise + capture workflows), 70% cashless: ~11 M / 63 M / 210 M actions at ~$50 / $40 / $25 per million |
| Observability (§5) | 1.5k | 3.5k | 6.0k | Managed Prometheus, Tempo storage, CloudWatch Logs IA, Grafana |
| Security: GuardDuty, Security Hub, Config, CloudTrail data events, Verified Access | 1.2k | 1.5k | 2.5k | |
| KMS, Secrets Manager | 0.2k | 0.3k | 0.5k | |
| DR region | 0.3k | 3.2k | 5.0k | Launch: **headless** Aurora Global Database secondaries (storage and replicated writes only) + S3 replication; Year 1: warm standby |
| Non-production (staging at reduced prod topology, dev) | 5.0k | 7.0k | 10.0k | Spot nodes for stateless pools; dev scaled to zero at night |
| **Total** | **~19k** | **~36k** | **~64k** | Without L1–L3: ~22k / ~50k / ~103k |
| **Per completed trip** | **$0.013 (RM 0.06)** | **$0.004 (RM 0.018)** | **$0.002 (RM 0.01)** | |

Notes:
- **Launch is dominated by fixed cost**: three AZs, four Aurora clusters and non-production environments are paid
  for whatever the volume. That is the price of the availability NFRs, accepted.
- **Headless Aurora secondaries** at launch: the DR region keeps a replicated storage volume without instances.
  Adding a writer adds ~10–15 minutes to the region runbook, which fits in its 4 h target (DR doc §5.2). This
  refines ADR-0011's pilot light.
- **Temporal Cloud** reaches ~$5k per month at Year 3. Self-hosting (ADR-0008's fallback) would cost roughly
  $2–3k per month in infrastructure plus on-call effort; review at Year 1 with real action counts.
- Valhalla's share depends on spike S-02; ±50% on that line is realistic until it runs.

## 4. Third-party and payment costs per completed trip (RM)

| Item | Assumption | RM per trip |
|---|---|---|
| Google Places (Autocomplete session ending in Place Details Essentials) | 0.7 searches per trip (the rest use saved, recent or pickup points); ~$5 per 1,000 | 0.016 |
| Reverse geocoding fallback | 0.4 provider calls per trip after the pickup-point DB; ~$5 per 1,000 | 0.009 |
| Google Maps SDK on mobile | Native mobile map loads currently not charged (to confirm in the ToS review, ADR-0002) | 0 |
| Masked calls | 25% of trips with a call, 1.5 min, ~$0.03 per minute plus number rental | 0.05 |
| OTP | ~0.05 sign-ins per trip, WhatsApp or SMS | 0.005 |
| KYC and liveness | ~0.03 checks per trip at $0.05–0.30 each | 0.007–0.04 |
| Other notices (SMS, email) | Rare SMS; email via SES | 0.002 |
| **Subtotal, third-party (excluding payment fees)** | | **~0.09–0.12** |
| Payment processing (PSP) | 70% cashless, average fare RM 18, 1.5–2% blended fee | ~0.20–0.25 |
| Payouts (DuitNow transfer) | Daily payout, ~15 trips per payout | ~0.01–0.03 |

**What this shows:** from Year 1, infrastructure is the smallest per-trip cost. Payment fees are about 10× and
vendor APIs about 5× infrastructure. Masked calls and Places are the vendor lines worth engineering effort: in-app
VoIP (notification open question 3), and more pickup points and recent places before calling Google.

## 5. Cost controls
- **Tags:** `service`, `env`, `team` on every resource (enforced by SCP and Terraform policy); Kubernetes cost split
  by namespace through split cost allocation data in the Cost and Usage Report.
- **Budgets and anomaly detection:** AWS Budgets per account and team; Cost Anomaly Detection alerts to the owning
  team; Google Maps and messaging vendors have daily spend alarms (identity already has one for OTP).
- **Unit metric:** cost per completed trip (NFR §9) reported monthly, split into infrastructure, vendors and
  payment fees, on the exec dashboard.
- **Engineering rules:** Graviton by default; Spot for non-production and batch (`tile-builder`, `traffic-builder`
  stage 1); log volume budget per service (observability §6); tail sampling for traces; rack-aware Kafka consumers;
  S3 lifecycle rules on every bucket.
- **Commitments:** Savings Plans after three months of stable usage, sized to 70% of the baseline; Aurora reserved
  instances once instance classes have held for a quarter.

## 6. Targets (proposed for NFR §9)

| Metric | Launch | Year 1 | Year 3 |
|---|---|---|---|
| Infrastructure per completed trip | ≤ RM 0.08 | ≤ RM 0.03 | ≤ RM 0.02 |
| Vendor APIs per completed trip (excluding payment fees) | ≤ RM 0.15 | ≤ RM 0.12 | ≤ RM 0.10 |

## 7. Biggest uncertainties
1. How long riders keep the home map open, which decides whether adaptive polling really saves ~60% (§2) — measure
   from client events in the first month.
2. Valhalla CPU per matrix call (S-02) and QUIC CPU per connection (S-01).
3. ap-southeast-5 prices for EC2, Aurora and ElastiCache (newer regions can price above Singapore).
4. Masked-call, KYC and messaging vendor prices (not yet chosen).
5. Temporal action counts per trip in practice.

## 8. Price sources (checked 2026-12-03)
- CloudFront requests in the Asia Pacific group (which includes Malaysia): $0.0120 per 10,000 HTTPS requests —
  [CloudFront pricing](https://aws.amazon.com/cloudfront/pricing/pay-as-you-go).
- AWS WAF: $0.60 per million requests, $5 per web ACL, $1 per rule — [AWS WAF pricing](https://aws.amazon.com/waf/pricing).
- Google Maps Platform (Place Details Essentials and Geocoding about $5 per 1,000 after free caps; Autocomplete
  requests in a session that ends in Place Details not charged separately) — [Google Maps Platform pricing](https://developers.google.com/maps/billing-and-pricing/pricing).
  The search results showed several price versions; confirm against the live page before relying on them.
