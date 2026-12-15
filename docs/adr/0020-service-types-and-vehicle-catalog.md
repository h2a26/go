# ADR-0020: Service types — registry, offer, rules and car models as configuration; behaviour classes in code; car pictures served

| | |
|---|---|
| Status | **Proposed** — revision 2 (2026-12-15): the type registry becomes configuration (owner's decision S1) |
| Date | 2026-12-09; revised 2026-12-15 |
| Deciders | Principal Architect, owner |
| Related | [SVC FSD](../03-fsd/09-service-types.md), ADR-0018 (parameter store), ADR-0006 (BFFs), driver-supply and pricing TSDs, REG-02 |

## Context and problem statement
Service types (wire name `tier`) are compile-time today: `internal/driverstate.Tiers = [car, car_plus, car_xl]`, the
vehicle's tiers come from two hard-coded checks (age, seats), and the OpenAPI specs carry `enum: [car, car_xl, bike]`.
Grab-style service types need, per city, a different offer and different rules, and above all **model lists**
(about 80 models for 6 Seats, 300 for Plus) that ops change every few weeks. Vehicles store make, model and colour as
free text, so no rule can test the model and no app can show the right car picture.

## Decision drivers
1. Offering a type in a city, changing its names, order, fares, rules or model list must not need a deploy or an app
   release, and must be approved by a second person (ADR-0018).
2. Nothing new on the booking path; a type's data stays with the service that decides with it.
3. `tier_mask` bits are read by dispatch and location from masks older versions wrote, so a bit never changes meaning.
4. Riders must see the car that arrives, including a new model, without an app release.
5. Owner's decision S1 (2026-12-15): nothing about a service type is hard-coded. Everything is configurable,
   changeable, testable and reusable, and a change never breaks a running app or service or spreads to others
   (SVC-FR-11, SVC-BR-09).

## Considered options
1. **Keep it in code.** Every change is a deploy; model lists in Go don't scale.
2. **A central catalog service.** One place to look, but a new dependency for pricing, dispatch, driver-supply and both
   BFFs, against ADR-0018's driver 3.
3. **Split by owner.** What each city offers, and how it looks, in pricing; who may serve it, in driver-supply; car
   pictures from a CDN by key. Revision 1 kept the type IDs and bits in a code registry; revision 2 moves them into
   configuration (below).
4. **A general rules engine (CEL or OPA) for eligibility.** Flexible, but Grab's rules are a fixed handful of fields;
   a typed rule set is easier to validate, explain to drivers and review. CEL can be added inside driver-supply later.

## Decision
Option 3, with the type registry as configuration (revision 2).

- **Registry, in pricing** (revision 2). A global parameter set `pricing.service_types` (four-eyes, `SVC-P-11`): each
  type's ID, mask bit, behaviour class and family. The validator refuses a reused or moved bit, a removed type (a
  retired type stays, marked retired), a bit above 31, and a behaviour class the code does not have. Behaviour classes
  are the only code: at launch one, `car`. A type that needs new behaviour (pooling, metered taxi, bike, delivery)
  waits for its class to be built and accepted; a type that is a car ride with other rules, fares and names (Grab's
  JustGrab, Plus, Premium, Executive, 6-seater, Family, Pet, electric) needs configuration only.
  *Why pricing:* it already owns what can be sold per city and quotes only offered types, and the BFFs already read
  its catalog; a separate catalog service was rejected (option 2).
  *How others read it:* `GetCatalog` and a new `GetServiceTypeRegistry` RPC. Driver-supply and location keep the last
  registry they read in memory, poll pricing for it every 30 s in every pod (an activation event on a consumer group
  would reach one pod only), and start from the launch registry (the set's default) if pricing is down at start-up. A
  type ID a service does not know is skipped, never an error, so a registry change cannot take a service down
  (SVC-BR-09). Sets that name types check them against the registry only on a proposal and its approval, never when a
  stored version loads, so a retired type or an unread registry cannot stop a service from starting.
  *Mask width:* bits 0–31 fit `tier_mask` (`uint32`) in Valkey, events and RPCs. Before the 25th type, add a 64-bit
  field beside it (a new field, not a breaking change).
- **Offer, in pricing.** A parameter set `pricing.catalog`: per city, offered types in order, the default, names in
  English, Malay and Chinese, the one-line promise, seats, the lead and pictured model keys. Pricing already owns fares
  per city and type, and quotes only what the city offers. RPC `GetCatalog(city or point)` for the BFFs, edge-cached.
  Families come from the registry, not a list in code.
- **Rules, in driver-supply.** A parameter set `driver-supply.service_rules` holding SVC-P-01..10 per city and type,
  typed and validated: car and driver rules, whether a driver may switch the type off (`SVC-P-10`, decision S2), the
  weekly run's day and time (`SVC-P-08`) and the notice (`SVC-P-09`). Driver-supply already holds the vehicle, rating
  and cancellation figures.
- **Colours and picture keys** come from the picture manifest `design/cars/models.json` (versioned with the pictures):
  `internal/carpics` holds them, a test keeps it equal to the manifest, and no service types its own list.
- **Vehicle model catalog, in driver-supply.** Reference data, not a parameter set (hundreds of rows): `vehicle_models`
  with make, model, body type, segment, seat options and picture key, edited from the ops console with four-eyes and an
  audit trail. Vehicles reference a model and a colour from a fixed list. Model lists in rules name catalog IDs.
- **Who holds what.** Driver-supply evaluates car rules when a vehicle changes and driver rules in the weekly run, and
  stores the result per driver and type with the failing rule and the rules version. `GoOnline` builds `tier_mask` from
  held types minus those switched off. Dispatch and location are unchanged.
- **Pictures.** Rendered from `design/cars/models.json` by `design/cars/all.sh` and published to S3 behind a
  CloudFront distribution at immutable paths `cars/v<n>/<key>/<view>-<colour>.png`. The catalog and the driver card
  carry keys, not URLs. Apps bundle the three lead pictures and the four body-type fallbacks so the ride list draws at
  once and offline.
- **APIs.** `tier` stays the wire name. Its OpenAPI `enum` becomes a plain string, so a new type never breaks an old
  app; apps skip a type they cannot draw.

## Consequences
**Positive**
- Offer, names, order, fares, rules and model lists change by approved configuration; a new model's picture by
  publishing a file.
- Each decision records the version it used (the rule set and catalog versions on the driver's held types).
- Drivers see why they lack a type, which the [app UX](../06-delivery/app-ux.md) rules ask for.

**Negative / risks**
- Three parameter sets name the same IDs (registry, catalog, rules); each validator refuses IDs not in the registry,
  and a test checks every offered type has fares, rules, a behaviour class and pictures.
- Readers of the registry depend on pricing at start-up; the launch registry as default and "skip unknown types" keep
  that from becoming an outage, at the cost of a new type reaching a service a few seconds late.
- A model list maintained by ops can drift from the market; the "not listed" path (SVC-FR-04) and a quarterly review
  catch it.
- Migrating free-text make and model to catalog IDs needs a one-off review of existing vehicles (few before launch).

## Validation
- Offering Plus in a new city, and adding a model to its list, work through ops-bff with two approvers and no deploy.
- A new car-class type is added to the registry, given fares, rules, a model list and names, offered in a city and
  booked end to end with no deploy; an older app skips it.
- The SVC acceptance criteria pass in driver-supply and e2e tests.
- Review again before a non-car vertical (bike or delivery) or before the 25th type.

## Gate
Revision 2 reviewed by the owner; counsel's answer on vehicle age (decision S3, REG-02) recorded in `SVC-P-01` —
being a parameter, it does not block the build, only acceptance.

## Implementation
Revision 1 was built locally on 2026-12-09, ahead of acceptance, out of the docs-first order (the owner's decisions
were still open): see driver-supply TSD §5.7 and §12, the pricing TSD's service type catalog, and the BFF TSD.
Revision 2 was built locally on 2026-12-15, after the owner approved it and the TSDs: the registry
(`pricing.service_types`, `GetServiceTypeRegistry`, `internal/svctypes`, readers in driver-supply and location),
`SVC-P-08`, `SVC-P-09` and `SVC-P-10` in the rules set, families from the registry, and colours from
`internal/carpics`; unit, integration and `make e2e` tests pass. Not built: the picture CDN (the apps
bundle the pictures; `internal/carpics.Version` is the path version), ops editing of the model catalog, and a ratings
feed for the driver rules.
