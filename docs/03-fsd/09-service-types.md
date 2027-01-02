# FSD — Service types (`SVC`)

| | |
|---|---|
| Status | Draft. Names, rules and car lists are proposals for Product, Ops and Legal to confirm (REG-02) |
| Owner services | `pricing` (what is offered where), `driver-supply` (who may serve it), `dispatch`, `rider-bff`, `driver-bff` |
| Related | [ADR-0020](../adr/0020-service-types-and-vehicle-catalog.md), [Pricing](02-pricing.md), [Driver](06-driver.md), [Dispatch](03-dispatch.md), [app UX](../design/ux.md) |

A **service type** is what a rider chooses before booking (Just Go, 6 Seats, Plus). It makes the rider a promise about
seats, comfort or the driver, and so it carries rules that a car and a driver must meet. In code and on the wire it is
still called a `tier` (`car`, `car_xl`, `car_plus`); this document uses the product name.

## 1. How Grab defines them (Malaysia)

From Grab's own page, <https://www.grab.com/my/grab-service-types/>, as the owner shared it on 2026-12-09:

| Grab type | Promise | Car rules | Driver rules | Where |
|---|---|---|---|---|
| Standard (JustGrab) | Nearest car or taxi, fixed fare | Under 14 years, 4 passenger seats with belts, any model not on a rejected list, privately owned by a Malaysian | Rating above 4.5, no disciplinary issues or excessive cancellations, PSV licence and e-hailing insurance | Everywhere; every new driver gets it |
| Standard \| 6 Seats | 7-seater (6 passengers) | Under 14 years, 6 passenger seats with belts, no pickup or van, on a list of about 80 models | As Standard | Everywhere |
| Standard \| Plus | Comfortable sedan, top-rated driver | Made 2016 or later, segment B, C and above, no pickup or van, on a list of about 300 models that includes the whole 6 Seats list | Rating 4.85 or more, no disciplinary issues or excessive cancellations | All cities except Lahad Datu, Sandakan and Tawau |
| Premium | D-segment and above | 2016 or later, no damage inside or out, on its own list | Rating 4.85 or more | Klang Valley, Johor Bahru, Penang |
| Premium \| Exec | Luxury, trained driver | Toyota Alphard or Vellfire only, inspected by Grab | Rating 4.90 or more, completed Grab's training | Klang Valley, Johor Bahru, Penang |

What this tells us about the business:

1. **The model list is the real rule.** "Segment B, C and above" becomes a named list of models, because segments are
   fuzzy and riders judge the car they see. Lists overlap: every 6 Seats model also counts for Plus.
2. **Two kinds of rule.** Car facts (age, seats, body, model, ownership) and driver quality (rating, cancellations,
   discipline, training, inspection).
3. **Drivers never apply.** Grab re-assesses every Friday (every Monday for Exec, after training). A driver who drops
   below a rule loses the type and gets it back automatically once they meet it again.
4. **Availability is by city.** Premium is only in three metro areas; Plus is everywhere but three towns in Sabah.
5. **Standard is the base.** Every driver has it. Grab mixes taxis into it; we have no taxis at launch.

## 2. Our service types at launch

| Wire ID | Rider sees | Promise | Seats | Price |
|---|---|---|---|---|
| `car` | **Just Go** (Standard) | The nearest good car at a fair price | 4 | Base fare table |
| `car_xl` | **Standard \| 6 Seats** | Room for up to 6 riders | 6 | About 1.5 × Just Go |
| `car_plus` | **Standard \| Plus** | A newer, roomier sedan (and, once there are ratings, a top-rated driver: S5) | 4 | About 1.25 × Just Go; fees as Just Go |

Premium types come later. Each is one new wire ID, a fare table, a rule set and pictures (ADR-0020); nothing else
changes.

### 2.1 Pictured car models

Each type is shown with three real Malaysian models, drawn as our own stylised 3D cars (no maker logos or badges;
[design/cars](../../design/cars/README.md)). The first is the lead picture in the ride list; all three appear in the
type's "about" sheet. The picture should look like the car that actually turns up, so Just Go shows the cars most
drivers own, not flattering ones.

| Type | Lead | Second | Third | Why these |
|---|---|---|---|---|
| Just Go | Perodua Bezza | Perodua Myvi | Proton Saga | Malaysia's most common e-hailing cars; a rider sees one of these most days |
| Standard \| 6 Seats | Perodua Alza | Toyota Veloz | Mitsubishi Xpander | Current-generation 7-seaters from trusted brands, all on Grab's 6 Seats list; avoids older designs like the Exora |
| Standard \| Plus | Honda Civic | Toyota Corolla | Mazda 3 | Well-known C-segment sedans, all on Grab's Plus list; match "comfortable sedan" better than SUVs |

## 3. Functional requirements

| ID | Requirement | Priority |
|---|---|---|
| SVC-FR-01 | Which service types a city offers, their order, the default, names (English, Malay, Chinese), one-line promise, seats and pictures are configuration, changed without an app release | MVP |
| SVC-FR-02 | The rider sees only the types offered in the pickup's city. A type with no driver nearby still shows, marked "few cars nearby", and stays bookable (PRC `no_supply`) | MVP |
| SVC-FR-03 | Each type has an "about" sheet: promise, seats, the three pictured cars ("cars like …") and the driver standard | MVP |
| SVC-FR-04 | Drivers choose make, model and colour from lists. "My model isn't listed" sends it to ops, who add it to the vehicle model catalog | MVP |
| SVC-FR-05 | The driver app lists every type offered in their city: held or not, and for each one not held, the rule that is missing and their current value ("Your car is from 2014, Plus needs 2017 or newer") | MVP |
| SVC-FR-06 | A driver may switch off a type they hold, where `SVC-P-10` allows it for that type and city (decision S2) | MVP |
| SVC-FR-07 | Dispatch offers a job only to drivers who hold its type and have it switched on (DSP-FR-02) | MVP |
| SVC-FR-08 | After booking, the rider sees the assigned car's picture: its model's picture in its colour; if the model has none, its body type's picture in its colour; if the colour is "Other", no picture | MVP |
| SVC-FR-09 | Rule and list changes are versioned with four-eyes approval (ADR-0018). A change that would remove the type from drivers gives them `SVC-P-09` notice first | MVP |
| SVC-FR-10 | Availability below city level (a zone, such as an airport) | Later |
| SVC-FR-11 | Everything that defines a service type is configuration, not code (decision S1): the type itself (ID, mask bit, behaviour class, family), what each city offers and how it looks, fares, car and driver rules, model lists, colours, the switch-off policy and the weekly schedule. Each change is versioned, approved by a second person, validated before it activates, and testable without a deploy. Code holds only **behaviour classes** (at launch one: `car`, a point-to-point car ride); a type that needs new behaviour, such as pooling, metered taxi, bike or delivery, needs a new class in code first | MVP |

## 4. Business rules

| ID | Rule |
|---|---|
| SVC-BR-01 | Every active driver with an eligible vehicle holds Just Go. |
| SVC-BR-02 | A **vehicle** qualifies for a type when every car rule passes: age (`SVC-P-01`), passenger seats with belts (`SVC-P-02`), body type not excluded (`SVC-P-03`), and model on the type's list (`SVC-P-04`). Ownership and permits stay with onboarding (DRV §1, REG-02). |
| SVC-BR-03 | A **driver** qualifies when every driver rule passes: rating over `DRV-P-06` rated trips at least `SVC-P-05` once they have `SVC-P-06` rated trips; cancellation rate at most `SVC-P-07`; no open disciplinary case; any required training done. **Until ratings are built no type has such a rule (S5).** |
| SVC-BR-04 | A driver **holds** a type when both their active vehicle and they qualify. Whether the city offers it is separate: riders cannot book a type the city doesn't offer, so holding it there does no harm. |
| SVC-BR-05 | Car facts apply at once: a newly approved vehicle, or one that fails a rule (for example after a model correction), changes what is held immediately. Driver-quality rules are re-assessed weekly (`SVC-P-08`), so drivers are not moved in and out every day. Safety suspensions are separate (SAF). |
| SVC-BR-06 | A driver who loses a type for quality gets it back at the first weekly run where they qualify again. They can appeal only a data error (wrong model, year or seats), not the rating rule, which they can see (SVC-FR-05). |
| SVC-BR-07 | Lists may overlap: a car can hold 6 Seats and Plus at once, and both include Just Go. A Just Go booking may be served by a 6 Seats or Plus car at the Just Go fare. |
| SVC-BR-08 | Each type has its own fares, fees and surge (PRC-P-02, 03, 04, 07, 10, 11), dispatch limits (DSP-P-02, 03) and surge cells. |
| SVC-BR-09 | A configuration change never breaks a running app or service, and never spreads. Type IDs and mask bits are append-only and never reused; a retired type keeps its bit. A service or app that meets a type it does not know skips it. A change is refused unless every offered type has fares, rules, a behaviour class and pictures, so one bad entry cannot reach riders or drivers. |

## 5. Parameters

| ID | Name | Just Go | 6 Seats | Plus | Scope |
|---|---|---|---|---|---|
| SVC-P-01 | Maximum vehicle age | 14 years | 14 years | 10 years | per city, type [REG-02]; placeholders until counsel answers (decision S3) |
| SVC-P-02 | Passenger seats with belts | ≥ 4 | ≥ 6 | ≥ 4 | per type |
| SVC-P-03 | Excluded body types | pickup (allowed in Sabah and Sarawak), van | pickup, van | pickup, van | per city, type |
| SVC-P-04 | Model list | all models in the catalog | 6 Seats list | Plus list, which includes the 6 Seats list | per type |
| SVC-P-05 | Minimum rating | none (DRV-BR-07 applies) | none (DRV-BR-07) | none until ratings; then 4.85 (S5) | per city, type |
| SVC-P-06 | Rated trips before a rating rule applies | — | — | none until ratings; then 50 (S5) | per type |
| SVC-P-07 | Maximum cancellation rate, last 7 days | — | — | none until ratings; then 5 % (S5) | per city, type |
| SVC-P-08 | Weekly re-assessment | Friday 04:00 MYT | same | same | global |
| SVC-P-09 | Notice before a rule change removes a type | 14 days | 14 days | 14 days | global |
| SVC-P-10 | A driver may switch the type off | yes | yes | yes | per city, type (decision S2) |
| SVC-P-11 | Service type registry: ID, mask bit, behaviour class, family | `car`, bit 0, class `car`, standard | `car_xl`, bit 2, `car`, standard | `car_plus`, bit 1, `car`, standard | global, append-only (SVC-BR-09) |

Grab uses "made 2016 or later" for Plus; a rolling `SVC-P-01` of 10 years keeps the same effect without yearly edits.
Grab asks for a rating above 4.5 for Standard; we keep DRV-BR-07 (coaching at 4.6, review at 4.3) instead of
taking away a driver's only type.

## 6. Decisions for the owner

Taken by the owner on 2026-12-15 unless marked open.

| # | Question | Decision |
|---|---|---|
| S1 | Rider-facing names | **Decided as a principle**: no part of a service type is hard-coded; everything is configurable, changeable, testable and reusable, and a change never breaks anything or spreads (SVC-FR-11, SVC-BR-09). The names stay "Just Go", "Standard \| 6 Seats", "Standard \| Plus" as configured values and can change at any time without a release. Whether a new type needs no deploy was left to the architect: decided in ADR-0020 revision 2 (a registry in configuration; only behaviour classes in code) |
| S2 | May drivers switch off a type, Just Go included? | **Yes, like Grab** (`SVC-P-10`, default yes for every type; ops can turn it off per city and type). Grab drivers choose their service types in the driver app's Service Type setting, and Malaysian drivers report switching economy jobs off to keep only Plus, then getting few Plus jobs; Grab steers supply with entry criteria and incentives rather than a ban. Sources are older (2018–2020) and to be re-checked in the current Grab Driver app: [Lowyat forum, GrabCar Plus](https://forum.lowyat.net/topic/4748247/all), [Grab MY multi-city support](https://www.grab.com/my/blog/driver/car/multi-city-support-feature/), [Grab MY Auto Accept](https://www.grab.com/my/blog/driver/car/auto-accept-for-an-easier-drive-with-grab/), [Malay Mail on GrabCar Plus criteria](https://www.malaymail.com/news/money/2018/02/02/new-grabcar-plus-service-for-singapore-riders-to-pay-20pc-more/1568299). Watch Just Go supply after launch (fulfilment, DSP metrics) |
| S3 | Vehicle age limits | **Open: waiting for counsel** on APAD's e-hailing vehicle age rule (REG-02). 14 / 14 / 10 years are placeholders in `SVC-P-01`; counsel's answer is a parameter change, not code |
| S4 | Taxis in Just Go, as Grab does | **Not at launch** |
| S5 | Plus before there are ratings | **As Just Go** (2027-01-01): every driver with a car on the Plus list holds Plus, and cancelling, no-show and waiting cost the same as Just Go. Only the car rules and the fare are its own. When ratings are built, Plus is refactored: the driver rules of `SVC-P-05` to `07` come back |

## 7. Acceptance criteria

- A city with only Just Go and Plus offered shows exactly those two, in the configured order, with no app release.
- A 2014 Perodua Alza with 6 seats holds Just Go and 6 Seats, not Plus (age). A 2019 Honda Civic holds Just Go and Plus.
- Once there are ratings (S5): a Civic driver rated 4.90 over 120 trips holds Plus; at 4.81 after the next Friday run they hold
  Just Go only, and the driver app says why.
- Adding a model to the Plus list, approved by a second person, gives Plus to qualifying drivers at the next weekly run.
- A rider whose driver has a grey Honda City (no own picture) sees the grey sedan picture; a driver whose colour is
  "Other" shows no picture.
- A new car-class type (for example a Premium type with its own bit, fares, rules, model list and names) is added to
  the registry and offered in one city through ops-bff with two approvers, and booked end to end, with no deploy and
  no app release; an app that predates it still works and skips it if it cannot draw it.
- A registry change that reuses or moves a bit, or offers a type without fares, rules or pictures, is refused before
  it activates.
- A Just Go driver switches Just Go off and gets no Just Go offers; after ops sets `SVC-P-10` to "no" for Just Go in
  that city, the switch is refused and the driver gets Just Go offers again.
