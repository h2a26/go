# Design system

| | |
|---|---|
| Status | Approved by the owner on 2026-12-19. **Colours renewed 2027-01-01** from the radish; why and how: [colour.md](colour.md) |
| Date | 2026-12-19 |
| Built from | The variables, text styles and components in the [Figma file](../06-delivery/app-prototype.md), read on 2026-12-19 |
| Used by | Both apps on Android and iOS. How Android implements it is in go-android's `docs/04-tsd/design-system.md` |

Figma is where the look is designed. This page says what each piece is **for**, which Figma cannot.

## 1. Colour

Screens use **roles**, never raw colours. A role says what the colour means, so one can change without redrawing
screens.

| Role | Rider (light) | Driver at work (dark) | For |
|---|---|---|---|
| `surface` | white `#FFFFFF` | ink `#141211` | Screens and sheets |
| `surface-raised` | `#F6F4F2` | `#292624` | Cards, fields, banners |
| `text` | ink `#141211` | white `#FFFFFF` | Everything people must read; icons, countdown, progress |
| `text-quiet` | `#555250` | `#BBB8B6` | Supporting text and quiet icons |
| `action` | radish `#C8103C` | lighter radish `#DD304D` | **The one main button, and nothing else** |
| `on-action` | white | white | Words and icons on the main button |
| `divider` | `#E1DDDB` | `#292624` | Separating content only, never the edge of a control |
| `outline` | `#878382` | `#7B7876` | Edges of unselected choices and fields; buttons on dark |
| `outline-strong` | ink `#141211` | – | Edges of outline buttons, and of what is selected or focused |
| `surge` | `#FBE8BB` with ink text | `#292624` with white icon | A banner: higher fares, or something else worth knowing first |
| `busy` | – | `#FFC84D` | Areas on the driver's map where fares are higher |
| `danger` | `#7F0A00` | `#FF9587` | Errors, SOS, things that cannot be undone |
| `on-danger` | white | ink `#141211` | Words and icons on a danger surface |
| `success` | `#105F2C` | `#87E19B` | Paid, done, online |
| `disabled` | text-quiet on divider | text-quiet on raised | Controls that cannot be used yet |
| `plate` | `#0B0B0D` with white text | the same | Number plates only |
| `location` | `#5629D8` | `#B4A7FF` | "You are here" only, with a white ring |

**Measured contrast**

| Pair, rider; driver | Ratio | Needs |
|---|---|---|
| Words on the main button | 5.8; 4.6 | 4.5 |
| Main button against the screen | 5.8; 4.1 | 3 |
| Words on danger | 10.8; 8.8 | 4.5 |
| Quiet text on a raised surface | 7.1; 7.6 | 4.5 |
| Danger on a raised surface | 9.8; 7.1 | 4.5 |
| Success on a raised surface | 7.1; 9.5 | 4.5 |
| Outline on the screen | 3.8; 4.3 | 3 |
| **Divider on white** | **1.4** | 3 if it marks a control |

**Rules for red**

- **Red means "go on".** It is the one main button and the logo. Never text, a link, an icon, progress, a chart or
  anything on the map.
- **Red never warns.** `danger` is a different, darker colour (light pink on dark screens), always with an icon and
  words, and never on a round button.
- **Red never deletes or cancels.** Such a button is an outline button whose label says what happens.
- **No red main button beside an emergency button.** People take red for the emergency. So "I'm OK" (R29, D32), "Close"
  and "Back to the trip" are outline buttons.
- On dark screens the logo is white.

`divider` is too faint for the edge of a control, so controls use `outline`.

Rider screens are light and driver screens are dark, whatever the phone's setting. That includes the driver screens
used while parked (account, earnings), as approved with D27 and D31: one look, and no bright screen at night.

## 2. Type

Roboto everywhere; the phone supplies matching Chinese characters. Sizes are `sp`, so they follow the person's setting.

| Style | Size / line | Weight | For |
|---|---|---|---|
| Rider/Headline | 26 / 32 | Medium | The question a screen asks |
| Rider/Title | 20 / 26 | Bold | Sheet and card titles, prices |
| Rider/Subtitle | 18 / 24 | Bold | Section titles |
| Rider/Body, Body strong | 16 / 22 | Regular, Medium | Text, buttons |
| Rider/Label, Label strong | 14 / 20 | Regular, Medium | The smallest text we use |
| Rider/Plate | 48 / 56 | Bold | Number plate |
| Driver/Clock | 104 / 112 | Bold | Offer countdown |
| Driver/Amount | 72 / 84 | Bold | What they keep; cash to collect |
| Driver/Button | 36 / 44 | Bold | Main action while working |
| Driver/Head | 32 / 38 | Medium | Where to, what next |
| Driver/Body, Body strong | 24 / 30 | Regular, Medium | The smallest text while moving |
| Driver/Note, Note strong | 18 / 24 | Regular, Medium | The smallest text while stopped |

Numbers that change (countdown, fare, distance) use fixed-width digits so they do not jump.

**At 200 %:** the main button stays pinned and the rest scrolls; prices move under names; button rows wrap to two per
line; the driver's map shrinks, then goes; map labels keep their size; "RM" never separates from its number.

## 3. Space, shape and depth

| Token | Value |
|---|---|
| Spacing | 4, 8, 12, 16, 20, 24, 36 dp. Screen edge 20 |
| Card corner; sheet corner | 20; 28 |
| Touch target | Rider 48; driver at work 76, at least 23 apart |
| Raised; Sheet shadow | 4 down, 12 blur, 16 %; 4 up, 24 blur, 14 % |

**Larger screens and foldables.** Frames are drawn at 412 × 915 dp. Content fills the screen; sheets and forms stop at
600 dp wide and stay centred while the map fills the rest. Above 840 dp wide, the map and sheet sit side by side.
Folding or turning the phone never loses what was typed or which step it was.

## 4. Components

| Group | Components | Rule |
|---|---|---|
| Actions | Button, Driver button, Round button, Action tile | One Main button per screen, at the bottom. Its label says what happens |
| Choosing | Tier, Choice, Place row, List row | Selected has a filled mark **and** a dark edge |
| Entering | Search field, Text field, Code field | Label always visible; the error sits under the field |
| Telling | Banner, Status banner, Short message, Info card, Map label, Step, Empty state, Placeholder | A banner for something lasting; a short message for something that just happened |
| Money | Money row, Offer fact | The total is last and bold. Discounts show a minus sign and a word |
| People and cars | Driver card, Plate, Car, Map car | The plate is the largest item until the ride starts |
| Trip | Trip leg, Map, Handle | Pickup is a circle, drop-off a square: shape as well as colour |
| System | Status bar, Gesture bar | Drawn for realism; the phone supplies them |
| Safety | Emergency button | `danger` with `on-danger` words: a card with an icon and two lines, never round like the main button. Only for calling 999 and "I need help"; one per screen. Added 2026-12-30 |
| Android 17 | Location button | Drawn by Android with fixed wording and icon; we choose only its colours and shape |

Added for the rider screens on 2026-12-20: keyboard (a stand-in for the phone's own), fare line and progress bar.

Buttons have: normal, pressed, focused, disabled and busy. Other components get the states their screens need.

## 5. The map

- Our light and dark map styles show roads, water, and the few places that help people meet.
- Order on top: you, the car, the pickup, the drop-off, the route. At most two labels of ours at a time on a moving
  screen: where it ends, and what traffic adds.
- The camera keeps both the car and the meeting place in view. If the person moves the map, it stops following, and a
  button brings it back.
- Nearby cars are white and unlabelled. The assigned car has its real colour.

### 5.1 The route
*Approved by the owner 2026-12-24. Drawn in Figma, page "2 Route look": nine screens and a board, on the real
streets of KL from our own map, with real routes. The traffic in them is an example.*

| Part of the line | Light | Dark | When |
|---|---|---|---|
| Moving well, or no live traffic | `#5629D8` | `#B4A7FF` | Always the base. Without fresh speeds the whole line stays this colour |
| Slow | `#F59E0B` | `#FFB938` | Below about 60 % of the road's usual speed |
| Heavy | `#E5322D` | `#FF5A52` | Below about 35 % |
| Standing still | `#8F1023` | `#C2183A` | Below about 15 %, or closed |
| Another road | `#AAA6C9` | `#8581A3` | The road just left, or a quicker one on offer, with its time |

- **Why violet.** Red, amber and green already mean traffic, water is blue, and ink looks like a border. On light maps
  each stretch has a darker edge, so amber can be read. The pickup has the same violet: it is where your way begins.
- **Colour never stands alone.** A bubble ("+6 min") or a line in the sheet says the same in words.
- **Journey strip:** the whole trip as one bar in the same colours, with the car on it. It is on R13 and D21.
- **The fare.** When traffic or another road changes the arrival time, R13 says that the fare stays the same.

| Moment | What happens |
|---|---|
| The line appears | It draws itself from start to end in 0.6 s, then the bubbles come |
| The car drives | The road behind it goes |
| Time | Minutes count down on the phone. The clock time changes only when it moves by 2 minutes or more |
| Traffic changes | Stretches fade in 0.3 s and never blink. From 3 more minutes, one line says where and how long |
| Another road | The old one turns pale with its old time, and goes after 6 s |
| Quicker road, driver | Offered from 3 minutes saved, only when slow or stopped. No answer keeps the road |
| Navigating | The map tilts and turns with the car, with an arrow on the road at the turn (§5.2) |

### 5.2 Navigation (D36)
*Approved 2026-12-29 with MAP-3b. Figma, page "3 Navigation".*

The phone is in a holder, and Malaysian law allows it there only hands-free. So the driver hears what to do, and looks
only to confirm it. **One look answers one question: what do I do next, and how soon?**

| Part | Holds | Size |
|---|---|---|
| Turn card, top | Arrow, distance, then the road or the sign. **Violet while the turn is near, dark while it is far** | Arrow 84 dp; distance 52 sp; road 28 sp, two lines at most |
| "Then" | The next turn's arrow, only when it follows within 10 s | 24 sp, arrow 36 dp |
| Lanes | One arrow per lane; ours are white, the others quiet and smaller | 52 dp each, at most 6 |
| Map | The road ahead, buildings, the white arrow on the road at the turn, us in the lower third | Tilted 50°, heading up |
| Speed, left | The car's own speed, from GPS. It is not a speed limit | 68 dp, white |
| Round buttons, right | Voice; the whole way | 76 dp, 23 dp apart |
| Bottom panel | Arrival time, minutes and distance, the journey strip; Safety and Close | Time 40 sp; buttons 76 dp high |
| Near the end | "I've arrived" or "End trip" takes the place of the times | Driver button, 88 dp high |

- **"Near" starts with the first sentence**, about 35 s before the turn. Violet then means "this is next". Red
  stays for the one main action, so on D36 it appears only on "I've arrived" and "End trip".
- **Colour never stands alone:** a lane to use is white and also bigger, and has a line under it.
- **The arrow on the road only repeats the card.** White on the driver's violet has a contrast of 2.1:1, too little
  to stand alone, so the arrow has a dark edge of its own. Check both in daylight on the test drives
  (S-05).
- **Nothing pops up over the turn card.** News ("New road", "No GPS") is one line under it, and goes by itself.
- **No typing, lists or swipes** while driving. Every action is one tap.
- The sign's exit number is a small plate, as on the road.
- With less motion asked for, the map does not tilt or turn smoothly: it moves in steps.

## 6. Motion, sound and touch

| Event | Motion | Sound and vibration |
|---|---|---|
| Press | Under 100 ms | Light tap |
| Sheet or step changes | 250 ms, slowing at the end | None |
| Car moves on the map | Smooth between positions, never faster than the data | None |
| Driver found, driver arrived | Sheet rises | Short sound and vibration |
| **New offer** | Full screen at once, no delay | Its own repeating sound and strong vibration until answered |
| Last 5 seconds of an offer | The number pulses once a second | A tick each second |
| SOS sent | None | Strong vibration |

When the phone asks for less motion, movement becomes a fade. Nothing depends on sound alone.

## 7. Words

**Voice:** calm, short and exact. Say "you". No exclamation marks, no jokes about money or safety, no blame.

| Instead of | Write |
|---|---|
| "Confirm" | "Book for RM 16.00" |
| "Error 409" | "This booking is still going through. You won't be charged twice." |
| "Payment failed" | "Your bank declined the card. You have not been charged. Try another way to pay." |
| "You missed the offer" | "Offer ended. You're still online." |

**Core words.** The Malay and Chinese are drafts; a native reader of each must approve them before launch.

| English | Bahasa Malaysia | 简体中文 |
|---|---|---|
| Where to? | Hendak ke mana? | 想去哪里？ |
| Pickup | Tempat ambil | 上车地点 |
| Drop-off | Destinasi | 目的地 |
| Book | Tempah | 预订 |
| Cancel ride | Batalkan perjalanan | 取消行程 |
| Your driver is here | Pemandu anda sudah tiba | 司机已到达 |
| Safety | Keselamatan | 安全 |
| Share trip | Kongsi perjalanan | 分享行程 |
| Go online; Go offline | Mula terima kerja; Berhenti terima kerja | 开始接单；停止接单 |
| You keep | Anda terima | 您的收入 |
| Collect cash | Kutip tunai | 收取现金 |

Amounts are "RM 16.00", times are 24-hour on receipts and "3 min" for waits, distances are km with one decimal.

## 8. Stage 1 audit, 2026-12-19

Done in Figma and approved by the owner on 2026-12-20. Version history has the file before and after.

| # | Change | Result |
|---|---|---|
| 1 | Colours named by role | 27 roles in three groups: `rider/`, `driver/` and `both/`. Components and screens use them; drawings on the map keep raw colours |
| 2 | Faint control edges | `outline` on every unselected choice: from 1.4 to 3.6 |
| 3 | Missing components | Text field, code field, status banner, empty state, placeholder, short message, location button |
| 4 | Missing states | Buttons of both apps: pressed, focused, disabled, busy. Other components get theirs with the first screen that needs them |
| 5 | Two screens with one ID | R28 and D31, with their 200 % versions |
| 6 | Offer time, and promises the backend cannot keep | D15 shows 15 seconds. A red note under each frame names what it waits for |
| 7 | Wider screens and languages | R04 and R07 at 673 dp; D15 in Malay and Chinese, also at 200 %; R04 without a shared location |

**Checked by script on all frames:** no text under its contrast target, no control under its touch target, every frame
name used once. Text runs past the bottom only on three 200 % screens, which scroll.

**Left for stage 2:** on R07 the sheet covers the destination on the map, on a phone and on a foldable.
