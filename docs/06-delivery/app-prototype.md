# App prototype: design both apps in Figma before building them

| | |
|---|---|
| Status | Stages 0, 1 and 2 approved; stage 1 on 2026-12-20, after its [audit](../design/design-system.md#8-stage-1-audit-2026-12-19), and stage 2, the core flow, the same day. Stage 3: the six screens for the first release approved the same day |
| Date | 2026-12-09, revised 2026-12-19 |
| Decided by | Owner: a Figma prototype of both apps comes before their feature code |
| Figma file | [Go apps](https://www.figma.com/design/7BIEJcBogU7bPBqLKFgzFn) (in the owner's drafts) |
| Inputs | [Rider](../03-fsd/05-rider.md), [Driver](../03-fsd/06-driver.md) and [Safety](../03-fsd/07-safety.md) FSDs; go-android's rider and driver TSDs |

**Colours and logo below are history.** Since 2027-01-01 the apps and the file use Radish's [colours](../design/colour.md) and
[mark](../design/logo.md). What is drawn and what is not: [screens](../design/screens.md).

This page lives here, not in `go-android`, because the iOS apps will use the same design.

## 1. What changes

- **No new app screens in code until their flow is approved in Figma** (§5). Fixes to what exists carry on.
- **The walking skeleton stays.** It proved the hard parts: sign-in, the stream, offers, location, release builds.
  Its screens are placeholders and get replaced, flow by flow.
- **Backend work is not blocked** by the prototype.

The FSDs still say what the apps do. Figma says how it looks and flows. If a design needs different behaviour, the
FSD changes first.

## 2. Scope

Every MVP screen, including those the backend cannot serve yet, so that the design is whole: 33 for riders and 35 for
drivers. The list, with each screen's requirement, endpoints, backend status and states, is
[design/screens.md](../design/screens.md). Screens marked **Core** there are the first clickable version: 12 for riders
and 11 for drivers.

## 3. Design rules

- **Android first:** Material 3, frames of 412 × 915 dp, system font (Roboto), 48 dp minimum touch targets.
- **Accessible:** WCAG 2.2 AA contrast, and layouts that hold at 200 % text (proposed as AND-N-13 and 14 in go-android).
- **Driver screens are read at arm's length, in sunlight and at night:** one main action per screen, large type, and
  nothing that needs typing while moving.
- **Three languages:** drawn in English; every button and title is checked with its Bahasa Malaysia text, usually
  the longer one, and with Simplified Chinese.
- **Real data:** Klang Valley places, RM fares, Malaysian plates and names. Never real people's details.
- **The map is drawn**, not a screenshot of Google Maps, whose imagery has its own licence terms.
- **Our own look.** Nothing copied from Grab or any other app.
- **UX rules** for both apps, with the evidence behind them: [app UX](../design/ux.md) §3. They win over
  the look. What other apps do, and what we take from it: [research](../design/research.md).

## 4. How it is built

**One file:** Foundations, Components, Rider and Driver, with the car pictures and stage 0's drawings on pages of
their own, and a Flows page from stage 2. One file because both apps share the components, and sharing them between files needs a paid Figma plan.

**Built by script, from Chrome.** Claude opens the file through the Chrome extension and creates frames, components
and prototype links with Figma's own plugin API, in the page. Tested on 2026-12-09: frames, text, auto layout,
components, variables, prototype links and extra pages all work. The result is ordinary Figma layers the owner can
edit by hand; if both edit, agree who holds the file, since a script run could overwrite a manual change.

**The free plan** (checked 2026-12-19) shapes how we work:

| Limit | What we do |
|---|---|
| Files in a team folder hold 3 pages each, and a team 3 files ([pages][f-pages], [plans][f-plans]) | The file stays in the owner's drafts and is **never moved to a team folder**. Figma's pages do not state a page limit for drafts; ours already has more than three |
| No shared libraries | One file for both apps |
| No variable modes listed | Light and dark have their own named colours. Rider screens are light; the driver's online, offer and trip screens are dark, and stage 4 checks those in sunlight |
| No variables or conditions in prototypes | Each state is its own frame, linked by taps, delays and overlays |
| Version history lasts 30 days | At each approval, the design tokens and screen images are saved in `design/figma/`, and the owner saves a local `.fig` copy |
| No Dev Mode | Sizes and token names are in the docs and in layer names |
| 20 read calls a month through Figma's MCP server ([limits][f-mcp]) | Built through Chrome; MCP only for spot checks |

[f-pages]: https://help.figma.com/hc/en-us/articles/360038511293-Create-and-manage-pages
[f-plans]: https://help.figma.com/hc/en-us/articles/360040328273
[f-mcp]: https://developers.figma.com/docs/figma-mcp-server/rate-limits-access/

**Names carry the link to the screen list:** a frame is `R07 Choose a ride / surge`, so a frame, its FSD row and later its
composable can be matched.

## 5. Stages

Each stage ends with the owner's review in Figma. The next one starts on approval.

| Stage | Produces | Done when |
|---|---|---|
| **0. Look** | Two visual directions, each on the same three screens: R04 home, R07 choose a ride, D15 offer | The owner picks one, or a mix, and approves the [UX](../design/ux.md) on nine key screens |
| **1. Foundations** | Colours, type, spacing and icons as variables and styles; the shared components (buttons, fields, sheets, banners, fare line, driver card, map pieces) | The nine screens of stage 0 are rebuilt from components only, and contrast and 200 % text pass |
| **2. Core flow** | The **core** screens of both apps, linked: a rider books and finishes a trip, a driver goes online and drives it | Both run start to end on a phone in the Figma app |
| **3. The rest** | Every other screen and state in [screens.md](../design/screens.md) | Every row there has its frames |
| **4. Test** | Five riders and five drivers try it; what confused them gets fixed | Each finishes the core flow without help, or the cause is fixed |
| **5. Hand-off** | Colours, type and spacing copied into the app theme; frame links added to the TSDs | go-android can start building |

### Stage 0: the look

**Chosen by the owner on 2026-12-09: a mix.** Look A's layouts for riders, look B's layout for the driver's offer, and
look B's ink and tangerine in both apps. Roboto throughout: no extra font to ship, and one that works in all three
languages. The owner also asked for the UX to be explored before going on: that is [app UX](../design/ux.md), drawn on page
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

### Stage 1: foundations (built 2026-12-09, approved 2026-12-20)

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
model catalog use the same keys. New frames: R28 "About a service type" and D31 "Your service types" (first drawn as R08 and D30), which shows
the driver what they hold and what is missing.

**Measured on all 18 frames:** text contrast at least 6:1 on solid backgrounds; touch targets at least 48 dp, and
76 dp on the driver screens used while moving; every text colour is a variable.

**Text at 200 %** used Android's non-linear scaling, as remembered, so it needs confirming on a phone. It broke the
first version (D19's Start trip left the screen), which set these rules for both apps:

- The main button is pinned; what is above it scrolls.
- Cards stack: the price goes under or beside the name, and the car picture is dropped from the ride list.
- A row of buttons wraps to two per line. The driver's map shrinks, then goes.
- Map labels keep their size. Amounts never break: a non-breaking space joins RM and the number.

### Stage 2: core flow (approved 2026-12-20)

Reviewed in three parts: flow map, rider, driver.

**Flow map** (page "Flows", drawn and approved by the owner on 2026-12-20). 53 plain frames, 27 for the rider and 26
for the driver: the core screens, the states that break trust if missed, and the sheets they open. Each says what the
person needs to know and where every button and event leads. Names end in "/ flow map", so the finished screens keep the
plain names. Checked by script: 126 links, no dead ends, and every frame leads back to home. Both main flows were
clicked through in Figma's player, from R04 to R18 and from D10 to D23.

Drawing it found three states the list did not have ([screens.md](../design/screens.md) §4) and one open decision
([U3](../design/ux.md#5-decisions-for-the-owner)).

**Rider screens** (page "Rider", drawn and approved by the owner on 2026-12-20). The 12 core screens in flow order, with
their states below them, R10 because the search can end there, and R14 and R28 from stage 1. Eight more screens at
200 %, and R07 and R11 in draft Malay and Chinese. R07 now shows the whole route, on a phone and on a foldable.

- Checked by script on all 49 frames: contrast, touch targets, text inside its frame, colours by role, unique names.
- Clicked through in Figma's player from R01 to R18. Short delays stand in for events, such as a driver accepting.
- Loading is drawn on R07 and offline on R11 only; the other screens use the same parts in the same places.
- Safety stays on the screen when the connection is lost, because calling 999 needs no data.
- "R11 / first release" shows the screen with only what the backend can fill today.

**Driver screens** (page "Driver", drawn and approved by the owner on 2026-12-20). The 11 core screens in flow
order, with their states below them and the two sheets they open (D16, D22). Nine core screens and D31 at 200 %, and
D15, D18 and D23 in draft Malay and Chinese.

- Checked by script on all 47 frames: contrast, text inside its frame, colours by role, unique names. Screens used
  while driving have targets of at least 76 dp and text of at least 24 sp.
- Clicked through in Figma's player from D01 to D23, the cash trip. The states have their own start points.
- At 200 %, D19 keeps the clock, the contact buttons and "Start trip" in view; the rider's note scrolls.
- "D23 / finalising" follows the proposal in [U3](../design/ux.md#5-decisions-for-the-owner), which is not decided.
- The connection banner is drawn on D19 only; D18 and D21 use the same one.

**Saved in git:** the [tokens](../../design/figma/tokens.json) of stage 1 and
[images](../../design/figma/README.md) of all 96 stage 2 frames. The owner still has to save a local `.fig` copy.

### Stage 3: other screens (first part approved 2026-12-20)

**The six screens the first release (M1) also needs**, drawn and approved by the owner on 2026-12-20: R20 account menu,
R21 payment methods, R22 balance to pay, R27 update; D27 account menu, D30 update or signed out. With their states and
the checks of stage 2 (200 % text; R22 and D30 in draft Malay and Chinese), 38 frames, all
[saved in git](../../design/figma/README.md). One new component, "Menu row", light and dark. Decided while drawing:

- The driver's trip screens have no menu, so nobody can sign out during a trip.
- An app that is too old says so in one line during the trip (R13, D21). The update screen comes after the payment.
- D30 has a state for an account open on two phones, with "Use this phone".
- In the first release, a rider with a declined charge and no card cannot pay it, so cannot book. R32 closes this.

**Route look** (page "2 Route look", drawn 2026-12-23, approved 2026-12-24). The owner found the first route drawings not
realistic enough next to Grab's. Redrawn on real KL streets from our own map: R07, R11, R13 (no live traffic, heavy
traffic, quicker road), D18, D21 (heavy traffic, quicker road, navigating), and a board with the rules
([design system §5.1](../design/design-system.md#51-the-route)). The three R13 frames play by themselves in Figma's
player. They replace the older frames of these screens; their images are saved in git with
the app steps. Not drawn yet: 200 % text, Malay and
Chinese.

**Navigation** (page "3 Navigation", drawn and approved 2026-12-29). It grows out of the approved frame
"D21 On the trip / navigating": the choice of app on D18, and nine states of D36 (turn, roundabout, long road, exit with
lanes, wrong turn, no connection, no GPS, at the pickup, behind another app), with a board for the voice and the rules
([design system §5.2](../design/design-system.md#52-navigation-d36)). Roads, signs and lanes are real ones from our own
map. Not drawn yet: "End trip", voice off, 200 % text, Malay and Chinese.

**Safety, the first part of M2** (page "4 Safety", drawn and approved 2026-12-30). 47 frames and a board
with the rules: R15, R19, R24 (safety part), R29, D24, D32, the ways in from R13, R18, R20, D23, D27 and D36, and the web
page behind a shared link. The most important ones also at 200 %, and in draft Malay and Chinese. One new component, the
Emergency button.

- Checked by script: contrast, touch targets (76 dp while driving), text inside its frame, unique names. 32 tap links.
- Drawing it showed that the backend must change first: [trust-safety TSD §13.14](../04-tsd/trust-safety.md#1314-changes-for-the-apps-safety-screens-approved-2026-12-30).
- Not drawn: loading states, foldables, and other languages for the report and trip help.

**M2 in four parts**, each designed, approved, then built: safety; driver money (D25, D26, D33 to D35); rider money (R23,
R24 refunds, R30 to R33); driver sign-up and work (D04 to D09, D12 to D14, D28, D31).

**Every M1 screen is now designed.** The other screens of this stage belong to M2 and M3 and need their own plan.

Stage 2 is the first version worth showing to others. **App code for the core flow can start once stage 2 is
approved**, after copying its foundations into the theme; it does not wait for stages 3 to 5. The test in stage 4
may still change it.

## 6. Decisions for the owner

| # | Question | Proposed |
|---|---|---|
| 1 | Brand: is there a logo or colour to keep? | Decided: ink and tangerine, from the mix (§5). No logo yet. **Replaced 2027-01-01** by the [radish logo](../design/logo-radish.md) and [colours](../design/colour.md) |
| 2 | Booking for someone else at launch? (Rider FSD §6) | Leave out of the prototype |
| 3 | Fleet operators at launch? (Driver FSD §6) | Leave out of the prototype |
| 4 | Who are the ten testers? | Needed by stage 4 |
| 5 | Who pays when a driver asks the rider to cancel? | Decided: nobody ([app UX](../design/ux.md) §5) |
| 6 | Pay drivers for long pickups? | Settle before launch ([app UX](../design/ux.md) §5) |
