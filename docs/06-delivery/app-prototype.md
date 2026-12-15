# App prototype: design both apps in Figma before building them

| | |
|---|---|
| Status | Stage 0 approved. Stage 1 built, waiting for the owner's review |
| Date | 2026-12-09 |
| Decided by | Owner: a Figma prototype of both apps comes before their feature code |
| Figma file | [Go apps](https://www.figma.com/design/7BIEJcBogU7bPBqLKFgzFn) (in the owner's drafts) |
| Inputs | [Rider](../03-fsd/05-rider.md), [Driver](../03-fsd/06-driver.md) and [Safety](../03-fsd/07-safety.md) FSDs; go-android's rider and driver TSDs |

This page lives here, not in `go-android`, because the iOS apps will use the same design.

## 1. What changes

- **No new app screens in code until their flow is approved in Figma** (§5). Fixes to what exists carry on.
- **The walking skeleton stays.** It proved the hard parts: sign-in, the stream, offers, location, release builds.
  Its screens are placeholders and get replaced, flow by flow.
- **Backend work is not blocked.** Trust and safety can go on meanwhile; its SOS and share-trip screens are in the
  prototype.

The FSDs still say what the apps do. Figma says how it looks and flows. If a design needs different behaviour, the
FSD changes first.

## 2. Scope

Every MVP screen, including those the backend cannot serve yet, so that the design is whole. Screens marked
**gap** wait for a backend feature ([status §6.4](status.md)); they are drawn in the prototype, and built when the
backend is ready. Screens marked **core** are the first clickable version.

### 2.1 Rider (Go): 27 screens

| # | Screen | FSD | |
|---|---|---|---|
| R01 | Phone number | RID-FR-01 | core |
| R02 | Code | RID-FR-01 | core |
| R03 | Name and consents | RID-FR-02, 03 | gap |
| R04 | Home map with nearby cars | RID-FR-07 | core |
| R05 | Where to? (search; dropping a pin until search exists) | RID-FR-08 | core, search is a gap |
| R06 | Confirm pickup, note to driver | RID-FR-09 to 12 | core, pickup points and note are gaps |
| R07 | Choose a ride: tiers, fares, surge, promo | RID-FR-13, 14 | core |
| R08 | Payment method (sheet) | RID-FR-15 | core |
| R09 | Searching for a driver | RID-FR-17 | core |
| R10 | No driver found | RID-FR-17 | |
| R11 | Driver on the way | RID-FR-18, SAF-FR-01 | core |
| R12 | Driver arrived | RID-FR-18 | core |
| R13 | On the trip | RID-FR-20 | core |
| R14 | Cancel, with the fee shown first (sheet) | RID-FR-22 | |
| R15 | Safety: SOS, share trip, trip PIN (sheet) | RID-FR-20, SAF-FR-02 to 05 | gap |
| R16 | Call and chat | RID-FR-19 | gap |
| R17 | Change destination | RID-FR-21 | gap |
| R18 | Trip summary and fare | RID-FR-23 | core |
| R19 | Rate and report | RID-FR-23, SAF-FR-07, 08 | gap |
| R20 | Account menu | | |
| R21 | Payment methods, add a card | RID-FR-15 | |
| R22 | Outstanding balance | RID-FR-27 | |
| R23 | Trip history and receipt | RID-FR-24, 25 | gap |
| R24 | Trip help: refund, lost item | RID-FR-26, 29 | gap |
| R25 | Saved places | RID-FR-08 | gap |
| R26 | Settings: profile, language, delete account | RID-FR-02, 04, 05 | gap |
| R27 | Update required | ADR-0006 | |

States drawn as variants of these: offline banner, location denied, trip restored after the app was closed, surge,
quote expired, card needs 3-D Secure, booking blocked by a balance.

### 2.2 Driver (Go Driver): 30 screens

| # | Screen | FSD | |
|---|---|---|---|
| D01 | Phone number | ADR-0013 | core |
| D02 | Code | ADR-0013 | core |
| D03 | Selfie check | DRV-BR-03, 04 | core, vendor is a gap |
| D04 | Onboarding tracker | DRV-FR-01 | |
| D05 | Profile and bank account | DRV-FR-01, PAY-BR-08 | bank account is a gap |
| D06 | Vehicle | DRV-FR-04 | |
| D07 | Document capture | DRV-FR-01 | upload is a gap |
| D08 | Training, quiz and terms | DRV-FR-03 | |
| D09 | Suspended or rejected: why, and how to appeal | DRV-BR-08 | appeal is a gap |
| D10 | Home, offline | DRV-FR-05 | core |
| D11 | Home, online and waiting | DRV-FR-05 | core |
| D12 | Vehicle and cash preference (sheet) | DRV-FR-04, 05 | |
| D13 | Cannot go online: why, and what to do | DRV-BR-01 | |
| D14 | Demand map | DRV-FR-12 | |
| D15 | Offer with countdown | DRV-FR-06, DSP §4 | core |
| D16 | Decline reason (sheet) | DRV-FR-06 | |
| D17 | Offer as a notification, app behind another | DRV-FR-06 | core |
| D18 | To the pickup | DRV-FR-07 | core |
| D19 | Arrived, waiting | DRV-FR-07 | core |
| D20 | Trip PIN | SAF-FR-02 | gap |
| D21 | On the trip | DRV-FR-07 | core |
| D22 | Cancel reason (sheet) | Trip FSD | |
| D23 | Trip done: card fare, or cash to collect | DRV-FR-08 | core |
| D24 | Call, chat and SOS | DRV-FR-07, SAF-FR-03 | gap |
| D25 | Earnings: day, week, per trip | DRV-FR-09 | |
| D26 | Balance, payouts, refund recoveries | DRV-FR-09, 15 | payouts and recoveries are gaps |
| D27 | Account menu | | |
| D28 | Documents and vehicles, renewal | DRV-FR-04, 10 | renewal upload is a gap |
| D29 | Ratings and acceptance rate | DRV-FR-11, DRV-BR-05 | gap |
| D30 | Update required, or signed in elsewhere | ADR-0006, DRV-BR-04 | |

States drawn as variants: network lost (available, and on a trip), action waiting to send, fare finalising, offer
taken by someone else, moved offline by the server, low battery.

## 3. Design rules

- **Android first:** Material 3, frames of 412 × 915 dp, system font (Roboto), 48 dp minimum touch targets.
- **Accessible:** WCAG 2.2 AA contrast, and layouts that hold at 200 % text (proposed in go-android's rider TSD §10).
- **Driver screens are read at arm's length, in sunlight and at night:** one main action per screen, large type, and
  nothing that needs typing while moving.
- **Three languages:** drawn in English; every button and title is checked with its Bahasa Malaysia text, usually
  the longer one, and with Simplified Chinese.
- **Real data:** Klang Valley places, RM fares, Malaysian plates and names. Never real people's details.
- **The map is drawn**, not a screenshot of Google Maps, whose imagery has its own licence terms.
- **Our own look.** Nothing copied from Grab or any other app.
- **UX rules** for both apps, with the evidence behind them: [app UX](app-ux.md) §3. They win over the look.

## 4. How it is built

**One file, six pages:** Cover, Foundations, Components, Rider, Driver, Flows. One file because both apps share the
components, and sharing them between files needs a paid Figma plan.

**Built by script, from Chrome.** Claude opens the file through the Chrome extension and creates frames, components
and prototype links with Figma's own plugin API, in the page. Tested on 2026-12-09: frames, text, auto layout,
components, variables, prototype links and extra pages all work. The result is ordinary Figma layers the owner can
edit by hand; if both edit, agree who holds the file, since a script run could overwrite a manual change.

**Free-plan limit:** one variable mode, so Figma cannot switch light and dark by itself. The rider app is drawn
light and the driver's online, offer and trip screens dark; stage 4 checks the dark ones in sunlight.

**Names carry the link to this page:** a frame is `R07 Choose a ride / surge`, so a frame, its FSD row and later its
composable can be matched.

## 5. Stages

Each stage ends with the owner's review in Figma. The next one starts on approval.

| Stage | Produces | Done when |
|---|---|---|
| **0. Look** | Two visual directions, each on the same three screens: R04 home, R07 choose a ride, D15 offer | The owner picks one, or a mix, and approves the [UX](app-ux.md) on nine key screens |
| **1. Foundations** | Colours, type, spacing and icons as variables and styles; the shared components (buttons, fields, sheets, banners, fare line, driver card, map pieces) | The nine screens of stage 0 are rebuilt from components only, and contrast and 200 % text pass |
| **2. Core flow** | The **core** screens of both apps, linked: a rider books and finishes a trip, a driver goes online and drives it | Both run start to end on a phone in the Figma app |
| **3. The rest** | Every other screen, and the states in §2 | Every row in §2 has its frames |
| **4. Test** | Five riders and five drivers try it; what confused them gets fixed | Each finishes the core flow without help, or the cause is fixed |
| **5. Hand-off** | Colours, type and spacing copied into the app theme; frame links added to the TSDs | go-android can start building |

### Stage 0: the look

**Chosen by the owner on 2026-12-09: a mix.** Look A's layouts for riders, look B's layout for the driver's offer, and
look B's ink and tangerine in both apps. Roboto throughout: no extra font to ship, and one that works in all three
languages. The owner also asked for the UX to be explored before going on: that is [app UX](app-ux.md), drawn on page
"0 UX". It replaces the six frames below, which stay as a record.

#### The two looks (drawn 2026-12-09, page "0 Look")

| | Look A: calm and green | Look B: bold and dark |
|---|---|---|
| Idea | The map leads; soft, rounded sheets | Big type leads; squarer, high contrast |
| Colours | Pine `#0E4F45`, marigold `#F5B83D` | Ink `#1B1430`, tangerine `#FF7A3D` |
| Type | Roboto | Roboto, with Bricolage Grotesque for headings (a font to ship; §3 would change) |
| Watch | Green is Grab's colour too, though a brighter one | Long place names and Malay titles need smaller type: "Hendak ke mana?" set the home title's size |

Fares follow the pricing FSD's illustrative rates: 10 km, 20 min, surge 1.2. Measured: text contrast is at least 5:1 in
both, and buttons and rows are at least 48 dp tall. Text at 200 % has not been checked; that is stage 1.

### Stage 1: foundations (built 2026-12-09)

| Figma page | Holds |
|---|---|
| Foundations | 13 colours and the main sizes as variables, 16 text styles (Rider and Driver), 2 shadows |
| Components | 26 components, among them the cars, buttons, ride and choice cards, plate, driver card and map |
| Rider, Driver | The nine screens, rebuilt from those, each again with text at 200 % |
| 1 Cars | The car options compared |

**Cars.** The owner asked for better car icons, as Grab has. They are our own 3D models
([design/cars](../../design/cars/README.md)): white in the ride list and on the map (tangerine stays for the main
action), and the assigned car in its real body and colour, to help the rider find it. Map cars are seen from above and
point where they are driving.

**Service types** ([SVC FSD](../03-fsd/09-service-types.md), ADR-0020), added on 2026-12-09 at the owner's request
after studying Grab's: Just Go, Standard | 6 Seats and Standard | Plus, each pictured with three real models (Bezza,
Myvi, Saga; Alza, Veloz, Xpander; Civic, Corolla, Mazda 3) plus four body fallbacks. The `Car` and `Map car`
components have a `Model` variant per entry in `design/cars/models.json`, so Figma, both apps and the backend's vehicle
model catalog use the same keys. New frames: R08 "About a service type" and D30 "Your service types", which shows
the driver what they hold and what is missing.

**Measured on all 18 frames:** text contrast at least 6:1 on solid backgrounds; touch targets at least 48 dp, and
76 dp on the driver screens used while moving; every text colour is a variable.

**Text at 200 %** used Android's non-linear scaling, as remembered, so it needs confirming on a phone. It broke the
first version (D19's Start trip left the screen), which set these rules for both apps:

- The main button is pinned; what is above it scrolls.
- Cards stack: the price goes under or beside the name, and the car picture is dropped from the ride list.
- A row of buttons wraps to two per line. The driver's map shrinks, then goes.
- Map labels keep their size. Amounts never break: a non-breaking space joins RM and the number.

Stage 2 is the first version worth showing to others. **App code for the core flow can start once stage 2 is
approved**, after copying its foundations into the theme; it does not wait for stages 3 to 5. The test in stage 4
may still change it.

## 6. Decisions for the owner

| # | Question | Proposed |
|---|---|---|
| 1 | Brand: is there a logo or colour to keep? | Decided: ink and tangerine, from the mix (§5). No logo yet |
| 2 | Booking for someone else at launch? (Rider FSD §6) | Leave out of the prototype |
| 3 | Fleet operators at launch? (Driver FSD §6) | Leave out of the prototype |
| 4 | Who are the ten testers? | Needed by stage 4 |
| 5 | Who pays when a driver asks the rider to cancel? | Decided: nobody ([app UX](app-ux.md) §5) |
| 6 | Pay drivers for long pickups? | Settle before launch ([app UX](app-ux.md) §5) |
