# App UX: what riders and drivers need, and what we do about it

| | |
|---|---|
| Status | Approved by the owner: the first version on 2026-12-09, rules 10–16, §7 and §8 on 2026-12-19 |
| Date | 2026-12-09, revised 2026-12-19 |
| Part of | [App design](README.md); Figma page "0 UX". Evidence on other apps: [research.md](research.md) |

The look says how the apps feel. This page says what each screen must help people do, why, and how we will know it
works. It comes from our own business rules and from public reports on e-hailing in Malaysia. **We have not talked to
riders or drivers yet**: stage 4 of the prototype does that, and can overturn anything here.

## 1. What our business is asking of the apps

We are new, drivers will run us next to Grab, and cash is a launch payment method
([scope](../00-business/business-scope.md) §3, §6). So the apps have one job each:

- **Rider app:** make the promise (this fare, this car, this place) easy to see and easy to trust.
- **Driver app:** make each job quick and safe to judge, and the money impossible to misread.

## 2. What we learned

| # | Finding | How sure | What it means for us |
|---|---|---|---|
| 1 | Drivers press riders to cancel booked trips, and the rider pays the fee ([The Sun][sun], [letter to The Star, 2026][star]). One driver blames not seeing the destination before accepting | News reports and personal accounts | We already show drivers the destination area, and declining costs nothing (dispatch FSD §4, DSP-BR-04). Our cancel fee rule had the same hole; TRP-BR-12 closes it (decision U1) |
| 2 | Drivers say falling pay is the main problem ([FMT, 2026][fmt]). Grab now counts the drive to the pickup in what it pays, as a trial or for good depending on the source ([Grab][gsf], [Newswav, 2026][nw]); in November 2026 it said over 170,000 drivers had opted in ([research](research.md#1-grab) G3) | Driver group's claims; Grab's own page | Show what the driver keeps, and the whole time including the pickup. Our fares do not pay for the pickup: decision U2 |
| 3 | Pickup pins land in the wrong place, and large venues are the hardest ([Uber, 2021][uber]) | Company statement, no figures. Matches our own persona notes | Confirm the meeting place by name and instruction, not by pin alone |
| 4 | Riders report rude or intrusive drivers ([Sinar Daily, 2024][sinar]) and want help that is easy to reach ([The Star][star]). Grab now shows its safety tools during the wait, because some riders did not know they existed ([Grab, 2026][grab]) | Personal accounts; company statement | Safety and share-trip are visible from the moment a driver is assigned, not inside a menu |
| 5 | Screens used while driving should be read in two seconds, with 76 dp targets, 24 dp text or larger, and light text on dark at night ([Google, for car screens][cars]) | Published guidance, written for car displays, not phones | We adopt it for the driver screens used while moving |

## 3. UX rules

**Both apps**

1. **One question per screen.** The main action is at the bottom, within the thumb's reach, and says what happens:
   "Book for RM 16.00", not "Confirm".
2. **Money in ringgit, before the tap.** Surge shows the extra ringgit as well as the multiplier. A fee shows before
   the action that causes it.
3. **Never colour alone.** A state always has words or an icon too.
4. **One typeface, Roboto.** It is already on the phone, and Android supplies matching Chinese characters.

**Rider**

5. **Plan for the kerb.** Name the meeting place and how to find it; after booking, the number plate is the largest
   thing on the screen, drawn white on black like a Malaysian plate.
6. **Safety is in sight, not in the way:** a labelled button on every screen from assignment to drop-off.

**Driver**

7. **While moving** (D15, D17, D18, D21): buttons at least 76 dp tall, text at least 24 sp, dark, one main action, no
   typing. Labels inside the map and the system bars are exempt.
8. **While stopped** (D19, D20, D23): text at least 18 sp, main button at least 76 dp.
9. **What you keep, not what the rider pays**, is the big number on an offer. At the end of a cash trip it is the cash
   to collect.

**Both apps, added 2026-12-19**

10. **Every tap answers at once.** The button shows it was pressed within 100 ms. If the server takes longer than a
    second, the screen says what it is doing. A second tap never books, pays or accepts twice.
11. **The server decides what is true.** After a lost connection or a restart, the app opens on the screen for the real
    trip state. Old information stays visible, marked with its time, rather than a blank screen.
12. **An error has three parts:** what happened, whether money moved, and what to do next. No codes first; the
    reference for support comes last and small.
13. **Ask for a permission when it is needed**, after one sentence of why. Every refusal has a way forward: without
    location, the rider sets the pickup by hand.
14. **No drag or swipe as the only way** to do something, and never for accepting, starting or ending a trip.
15. **Time limits are visible and fair.** A countdown uses the server's clock and shows the number as well as a bar.
    Running out is never blamed on the person, and says what happens next.
16. **Plain words.** Short sentences, the same name for the same thing on every screen, and no blame. Amounts are
    written "RM 16.00" in all three languages.

## 4. The nine screens that carry it

| Screen | The moment | What the design does | Rules |
|---|---|---|---|
| R04 Home | "Get me home" | Search first, saved places one tap away; the map says cars are near | RID-FR-07, 08 |
| R06 Confirm pickup | Mall with several doors | Named meeting places with instructions; note to driver | RID-FR-09 to 11 |
| R07 Choose a ride | "Is this fair?" | Surge in ringgit, fare details one tap away, the fare on the button | PRC-FR-03, PRC-BR-01, 07 |
| R11 Driver on the way | "Which car is mine?" | Plate first; the meeting place; share and safety in sight; how long cancelling stays free | RID-FR-18, SAF-FR-01 |
| R14 Cancel | "My driver told me to cancel" | Fee first; that reason costs nothing | TRP-BR-01 to 04, 12 |
| D15 Offer | 15 seconds to decide (DSP-BR-03) | What you keep, whole time, pickup, where it ends; declining says it has no penalty | Dispatch FSD §4 |
| D18 To the pickup | Driving | Where, and one button: navigate. It becomes "I've arrived" within 150 m | TRP-FR-04 |
| D19 Waiting | "How long must I wait?" | One clock; when free waiting ends; what unlocks no-show | TRP-BR-05, 06 |
| D23 Collect cash | Rider is leaving | The cash, then what the driver keeps and what goes to Go | DRV-FR-08 |

**Measured on the nine frames:** text contrast at least 5.3:1 on solid backgrounds; no text outside its frame; the
sizes in rules 7 and 8 are met; the main Malay titles and buttons fit, and a three-digit fare fits after reducing the
driver's amounts to 72. Text at 200 % passes since stage 1
([app prototype](../06-delivery/app-prototype.md) §5). **Not checked yet:** Chinese, sunlight, or any real user.

## 5. Decisions for the owner

| # | Question | Answer | Changes |
|---|---|---|---|
| U1 | When a rider says the driver asked them to cancel, who pays? | **Decided 2026-12-09:** nobody. The rider's fee is waived at once and the driver is flagged for review. Repeated claims by one rider go to review too, since the reason is easy to misuse | Trip FSD TRP-BR-12, TRP-P-09. **Not built yet** ([screens.md](screens.md#3-what-the-core-flow-still-needs) N7) |
| U2 | Do we pay drivers for a long drive to the pickup? | Proposed: not in the prototype. Settle it before launch: Grab now pays for it and says so publicly, so drivers will compare | Pricing FSD; costs money |
| U3 | At the end of a cash trip, what does the driver collect if the final fare is not ready? It usually comes at once, but may take up to 15 minutes (TRP-BR-09, TRP-BR-10), and nobody waits that long at the kerb | Proposed 2026-12-20: the fare shown at booking, plus any carried fee. If the final fare is lower, the rider gets the difference as credit; if higher, we bear it | Trip and Payments FSDs, and the backend; D23 |

**Watch:** commission is capped at 20 % per trip for private cars, our launch rate, and the regulator is reviewing a
lower cap ([paultan.org, 2026][apad]). Rates are already configuration (PRC-FR-09); no screen should print the percentage.

**Backend gaps:** kept in one place, [screens.md §3](screens.md#3-what-the-core-flow-still-needs). The car picture is
closed by ADR-0020: the driver card carries `colour_code` and `picture_key`; a car with colour Other, an unknown model
or a vehicle added before the catalog has no `picture_key`, and the app then shows no picture rather than a wrong one.

## 6. How we will know (stage 4)

Five riders and five drivers, on their own phones. These are our targets, not industry figures:

| Task | Passes when |
|---|---|
| Rider: book a ride home from a mall | 4 of 5 finish unaided |
| Rider: "what will you pay, and why is it higher?" | 5 of 5 right |
| Rider: "which car is yours, and where do you meet it?" | 5 of 5 right, within 5 s |
| Rider: find help during a ride | 5 of 5, within 5 s |
| Driver: after a 2-second look at an offer, what do you keep and where does it end? | 4 of 5 right on both |
| Driver: "how much cash do you collect, and how much is yours?" | 5 of 5 right |

## 7. The two core journeys

What each step must settle in the person's mind, and what usually breaks it.

### 7.1 Rider: home from a mall

| Step | Screens | They need to know | What breaks it | What we do |
|---|---|---|---|---|
| Open | R04 | Are there cars near me? | Location off or wrong | Show the area we think they are in; let them correct it |
| Destination | R05 | Did it find the right place? | Two places with the same name | Area under every result; recent places first |
| Pickup | R06 | Where exactly do I stand? | The pin is on the wrong side of the building | A named place and an instruction; the pin is the backup |
| Price | R07 | Is this fair, and is it final? | Surge without a reason | The extra in ringgit, and "this fare won't change unless you change the trip" |
| Pay | R08 | How will I pay? | A card fails after booking | The method is on R07, before the button |
| Wait for a match | R09 | Is it working? Can I stop? | A spinner with no end | Say what is happening and that cancelling is free |
| Wait for the car | R11, R12 | Which car, where, how long? | Wrong car, wrong door | Plate first, meeting place second, time third |
| Ride | R13 | Am I safe, and on the way? | No way to get help quickly | Safety and share stay in sight |
| End | R18 | What did I pay? | Final fare still being worked out | Show the upfront fare marked "finalising"; never a blank |

### 7.2 Driver: one job

| Step | Screens | They need to know | What breaks it | What we do |
|---|---|---|---|---|
| Go online | D10, D03, D11 | Am I really online? | A hidden reason blocks them | One state in large words; each block names its fix (D13) |
| Offer | D15, D17 | Is it worth it? | Too much to read in 15 seconds | What you keep, whole time, pickup, destination area |
| Accept | D15 | Did I get it? | Connection lost at that moment | "Getting the job…" until the server answers; then D18, or "Offer taken", with no penalty |
| To the pickup | D18 | Where, and how do I tell them I'm here? | "Arrived" refused | Say how far away they still are |
| Wait | D19 | How long, and when am I paid for it? | Two clocks, unclear rules | One clock that names its next change |
| Drive | D21 | Where to? | Navigation covers the app | Return to the same screen; ending the trip is one tap, then a confirmation |
| End | D23 | How much cash, and how much is mine? | Mixing up the two amounts | Cash to collect is largest; what they keep is below, labelled |

## 8. Done means

A frame can go to the owner for approval when all of these hold:

| Check | Pass |
|---|---|
| Purpose | The main question of the screen is answered without scrolling |
| Data | Every value comes from a contract field, or is marked as a gap |
| States | Those listed for it in [screens.md](screens.md) are drawn |
| Contrast | Text 4.5:1; icons and borders 3:1 |
| Targets | 48 dp; on D15, D17, D18 and D21, 76 dp |
| Large text | Nothing is cut off at 200 %, and the main button stays visible |
| Languages | Title, main button and errors fit in Malay and Chinese |
| Colour | Every state is clear in greyscale |
| Names | The frame has its ID from [screens.md](screens.md) |

[sun]: https://thesun.my/malaysia-news/requests-to-cancel-e-hailing-rides-irk-passengers-PB11985802
[star]: https://www.thestar.com.my/opinion/letters/2026/02/09/e-hailing-safety-gaps-put-passengers-at-risk
[fmt]: https://www.freemalaysiatoday.com/category/nation/2026/06/06/shrinking-earnings-rising-costs-pushing-e-hailing-drivers-to-the-brink
[gsf]: https://www.grab.com/my/improved-earnings-structure/
[nw]: https://newswav.com/article/why-grab-malaysia-removed-its-flat-commission-model-A2612_QdOPRa
[uber]: https://www.uber.com/newsroom/smooth-pickup-experience
[sinar]: https://sinardaily.my/ampArticle/221889
[grab]: https://www.grab.com/my/press/others/safer-with-technology/
[cars]: https://developers.google.com/cars/design/design-foundations/visual-principles
[apad]: https://paultan.org/2026/12/08/e-hailing-commission-cap-indonesia-philippines-apad-review/
