# Design research: Grab, Bolt, inDrive and platform guidance

| | |
|---|---|
| Status | Approved by the owner on 2026-12-19 |
| Date | 2026-12-19 |
| Feeds | [ux.md](ux.md), [screens.md](screens.md) |

We study what other apps solved and where their users still struggle. We do not copy their look, art, icons or wording.

**Limits of this research.** It is desk research: company pages, store listings, news and published guidance. We have
not used the three apps side by side, and none of these sources shows their screens in detail. Anything about exact
layout is marked unknown. Screenshots from the owner's own phone, with personal details hidden, would close most of
that gap. We have not talked to riders or drivers; stage 4 of the [prototype](../06-delivery/app-prototype.md) does.

**How sure:** *High* = the company describes its own feature, or a published standard. *Medium* = named news reports.
*Low* = reviews, personal accounts, or marketing claims about results.

## 1. Grab

| # | Finding | How sure | What we do |
|---|---|---|---|
| G1 | At malls and airports, GPS is unreliable and rider and driver often mean different places. Grab lets riders pick a named pickup point, then shows landmark directions with photos after a driver is assigned ([Grab, 2019][g-venues]) | High on the feature; its effect is not measured there | Name the meeting place on R06 and repeat it on R11, when the rider starts walking |
| G2 | The driver's job screens were redesigned for more map, quick access to key features, and everything about a booking on one screen ([Grab, 2022][g-driver]) | High, but no layout details | D18 to D21 share one layout: the same things stay in the same place through the trip |
| G3 | Drivers are paid for the time and distance to the pickup from the moment they accept. Over 170,000 Malaysian drivers opted in, and their statements are itemised ([Grab, Nov 2026][g-pay]) | High on the change; the "over 5% more per minute" result is Grab's own | Our offer shows the pickup time and the whole job. **Our fares still do not pay for the pickup** ([ux.md](ux.md#5-decisions-for-the-owner) U2): this is now a stronger disadvantage than when we first noted it |
| G4 | Safety tools are shown when they matter, such as while waiting, because some riders did not know they existed ([Grab, Sep 2026][g-safe]) | High | The Safety button is on every screen from assignment to drop-off (rule 6) |
| G5 | Riders say drivers press them to cancel booked trips, and that they then pay ([The Sun][sun]) | Medium | Cancelling for that reason is free (TRP-BR-12). **The backend does not apply this yet**; see [screens.md](screens.md#3-what-the-core-flow-still-needs) |
| G6 | One reviewer waited over 20 minutes on "Searching" and was then charged to cancel ([Trustpilot][tp], read through a search summary) | Low | Searching has a visible limit of 3 minutes (TRP-P-06), and the screen says cancelling is free until a driver accepts |

## 2. Bolt

| # | Finding | How sure | What we do |
|---|---|---|---|
| B1 | Airport riders complained of wrong pickup points and no description of the area. A short description now shows at confirmation and while waiting, with walking steps one tap away ([Bolt Labs][b-air]) | Medium: read through a search summary, since the page refused our fetch | Same two moments as G1. Two companies reached the same answer |
| B2 | Pick-up codes in Malaysia are optional and can be limited to 6 pm to 9 am ([Lowyat.NET, 2025][b-code]) | Medium | Our trip PIN is on by default from 22:00 to 06:00 (SAF-FR-02). R15 says plainly whether it is on for this trip |
| B3 | Safety is grouped: emergency help, share location, trusted contacts, and a check on unexpected long stops; the rider's number and address stay hidden ([Bolt][b-safe]) | High; features vary by country | One Safety sheet (R15), with the ride check as its own prompt (R29, D32) |
| B4 | Reviews mention a scheduled ride missing until a restart, and a card trip switched to cash mid-ride ([App Store][b-store]) | Low: two of four reviews shown | The payment method stays visible during the trip, and the app always redraws from the server's state |

## 3. inDrive

| # | Finding | How sure | What we do |
|---|---|---|---|
| I1 | The rider proposes a fare; drivers accept or counter; the rider picks one by price, rating, arrival time or car ([paultan.org, 2021][i-my], [App Store][i-store]) | High | **Not adopted.** Our fare is fixed and guaranteed before booking (PRC-BR-01), and dispatch picks the driver. Bidding would need a different pricing and dispatch design |
| I2 | Drivers see the destination and price before accepting, and may decline without penalty ([App Store][i-store]) | High that it is promised | We already show the destination area and what the driver keeps, and declining costs nothing. D15 says so |
| I3 | Reviews complain of drivers asking for more money at the end, and of support that does not answer ([App Store][i-store]) | Low: two and three of the four reviews shown | R18 and D23 show the same amount to both people. R13 and R18 lead to help in one tap |

## 4. What all three share, and where we can be better

**Keep what people already know:** destination first, then pickup, then the car choice; a map above a bottom sheet;
price before booking; one large button. Being different here only makes people think harder.

**Be better at four things:**

1. **The meeting place.** Words, not only a pin, shown twice.
2. **The price.** Why it is higher, in ringgit; it never changes without the rider's action.
3. **The driver's decision.** What they keep, the whole time including the pickup, and where it ends, readable in two
   seconds.
4. **Being stuck.** Every error says what happened, whether money moved, and what to do next.

## 5. Platform guidance we adopt

| Topic | Guidance | Our target |
|---|---|---|
| Text contrast | 4.5:1; 3:1 for large text ([WCAG 2.2][wcag] 1.4.3) | 4.5:1 for all text |
| Icons, borders, map pins | 3:1 against what is next to them (1.4.11) | 3:1 |
| Larger text | Usable at 200 % (1.4.4) | Checked on every frame we approve |
| Touch targets | 24 px minimum (2.5.8); Android asks for 48 dp ([Android][a11y]) | 48 dp; 76 dp while driving |
| Dragging | Needs an alternative without dragging (2.5.7) | The pickup pin can also be set from a list or by search; no "swipe to accept" |
| Time limits | Must be extendable, except for real-time events (2.2.1) | We treat the 15-second offer as a real-time event. Quotes last 10 minutes and renew in one tap |
| Driving | 76 dp targets, 23 dp between them, 24 to 32 dp text, light on dark at night ([Google, for car screens][cars]) | Adopted for driver screens used while moving. Written for car displays, not phones |
| Location on Android 17 | Apps must ask for the least location they need, and use Android's own location button for one-time or infrequent requests, from 27 January 2027 ([Play policy][p-loc], [location button][p-btn]) | R04 and R06 are drawn with that button; go-android decides how |
| Foldables | From April 2027, apps must fill the screen and keep their state when folded or turned ([Android][p-fold]) | Two core screens are also drawn at foldable width |

## 6. Still to learn

| Question | How |
|---|---|
| Exact screens of the three apps in Malaysia today | Owner's own screenshots, or a supervised walk-through |
| What riders at malls and condos do when the pin is wrong | Stage 4 test |
| Whether drivers can judge an offer in two seconds | Stage 4 test |
| Malay and Chinese wording that sounds natural | A native reader of each, before launch |

[g-venues]: https://engineering.grab.com/poi-entrances-venues-door-to-door
[g-driver]: https://www.grab.com/my/blog/driver/new-interface
[g-pay]: https://www.grab.com/my/press/others/effortbasedmodel2026/
[g-safe]: https://www.grab.com/my/press/others/safer-with-technology/
[sun]: https://thesun.my/local_news/requests-to-cancel-e-hailing-rides-irk-passengers-PB11985802
[tp]: https://www.trustpilot.com/review/grab.com
[b-air]: https://medium.com/bolt-labs/how-we-improved-bolt-users-airport-travel-experience-cdbbd9d4af82
[b-code]: https://www.lowyat.net/2025/355532/bolt-pick-up-codes/
[b-safe]: https://bolt.eu/en/rider/safety/
[b-store]: https://apps.apple.com/app/id675033630
[i-my]: https://paultan.org/2021/10/01/indriver-ride-hailing-service-debuts-in-malaysia-passengers-get-to-negotiate-ride-fare-with-drivers
[i-store]: https://apps.apple.com/app/780125801
[p-loc]: https://support.google.com/googleplay/android-developer/answer/18100766?hl=en
[p-btn]: https://developer.android.com/guide/topics/permissions/private-alternatives/location-button
[p-fold]: https://developer.android.com/blog/posts/google-play-adaptive-quality-standards
[wcag]: https://www.w3.org/TR/WCAG22/
[a11y]: https://developer.android.com/design/ui/mobile/guides/foundations/accessibility
[cars]: https://developers.google.com/cars/design/design-foundations/visual-principles
