# Colour: red is Radish, and red means go on

| | |
|---|---|
| Status | **Approved 2027-01-01: the radish red button** (owner). In the [design system](design-system.md) §1. The apps follow next |
| For | Both apps, on Android now and iOS later |
| Goes with | The approved [logo](logo-radish.md) |

![The colours of the plant, and the job of each colour in both apps](colour-palette.svg)

## 1. The idea

Four colours come from the plant itself.

| Part of the radish | Colour | Job |
|---|---|---|
| Skin | Radish red `#C8103C` | **The logo, and the one main button** |
| Flesh | White | The rider's screens; the words on red |
| Leaf | Green | Good: paid, done, online |
| Soil | Near-black | Text; the driver's screens |

Three more are needed that the plant cannot give, because they carry a meaning: **violet** for your way on the map,
**amber** for "this costs more", and a **dark brick red** for danger.

Everything else is black, white and grey. So on every screen the eye finds one red thing: the next step.

## 2. The choice, and what it asked for

We built two versions and compared them on the real screens: a quiet button (black, and soft white for the driver) and
a radish red one. The quiet one was our advice. **The owner chose red**, because Radish should be seen inside the app
too, not only on its icon.

![Above: the quiet button. Below: the first red button](colour-directions.png)

The comparison showed where red is hard. Each point was then solved or is named here.

| Problem with the first red | What we did | Before | Now |
|---|---|---|---|
| "Book" looked like "Call 999" | **Danger became much darker on light screens**, and keeps its own shape: a card with an icon and two lines, never a round button | 9, worst 7 | **17, worst 13** |
| "Accept" was faint on the dark screen | **The driver has a lighter red**, `#DD304D`, as light as white words allow | 3.2 to 1 | **4.1 to 1** |
| The same for red-blind drivers | The white words (18.7 to 1 against the screen) show the button too | 2.2 to 1 | 2.9 to 1 |
| "I'm OK" in red, right under "I need help" (R29, D32): a frightened person could tap the wrong one | **No red main button beside an emergency button.** "I'm OK" is an outline button | – | – |
| White words on the driver's pink "Call 999" | Words on danger have **their own colour** now: black for the driver | 2.1 to 1 | **8.8 to 1** |
| A red cursor made a field look wrong | The cursor is the text colour | – | – |
| The app painted map areas in the button's colour | The pickup area is violet, busy areas are amber | – | – |
| Red button near a red jam on the map | Not solved: a jam is red everywhere in the world. Red stays off the map, and the sheet says "+6 min" in words | 8, worst 7 | 8, worst 7 (driver 10, worst 5) |

![Where red and danger meet: today above, new below](colour-danger.png)

The number for two colours is the distance between them: first for full colour vision, then the worst of three simulated
kinds of colour blindness. Under about 10 is hard to tell apart at a glance; that limit is ours.

## 3. Where you see red

![Start screens, receipt, icons and notifications](colour-radish.svg)

| Place | How |
|---|---|
| Main button | At most **one per screen**, at the bottom, always a round button |
| App icon, notifications | Rider: white radish on red. Driver: red cut radish on white |
| Start screen | Rider: red. Driver: dark with a white radish, so no bright flash in a dark car |
| Receipt and shared trip page | One small red radish at the top |
| Never | Text, links, icons, progress, charts, the map, warnings, a button that deletes or cancels something, or any button beside an emergency button |

On dark screens the logo is white.

**Red alone does not make us different.** RedTaxi, a taxi app also in the Malaysian store, uses almost exactly our red
(distance 2). What can set us apart is the shape. A lawyer should look at both together.

## 4. The rules, from Apple's guidance

| Apple's guidance [1] [2] [3] | Our rule |
|---|---|
| Do not use one colour for different meanings | **Each colour has one job.** A new job needs a new decision, not a free colour |
| Use the brand colour with care, for the main action | Red is the logo and the one main button (§3) |
| Never tell something by colour alone | A shape, icon or word always says it too: circle for pickup, square for drop-off |
| Dark is designed, not turned over | The driver's dark set has its own values, its own red included |
| At least 4.5 to 1 for text; aim for 7 with your own colours | **7 to 1 for all text.** Two exceptions: the large bold words on the main button, and controls that cannot be used yet |

What these rules repair: before, orange had at least five jobs on the driver's offer screen (Accept, countdown, cash
icon, clock, pickup), and every grey and dark background was tinted purple.

## 5. The colours

Role names stay as they are in Figma and the code. `on-danger` and `busy` are new.

| Role | Rider | Driver | Before, rider / driver | Job |
|---|---|---|---|---|
| `action` | `#C8103C` | `#DD304D` | `#FF7A3D` | The one main button |
| `on-action` | white | white | `#1B1430` | Words on it |
| `text` | `#141211` | `#FFFFFF` | `#1B1430` / white | Text, icons, countdown, progress |
| `surface` | `#FFFFFF` | `#141211` | white / `#1B1430` | Screens and sheets |
| `surface-raised` | `#F6F4F2` | `#292624` | `#F2EFFA` / `#30264F` | Fields, cards, tiles |
| `text-quiet` | `#555250` | `#BBB8B6` | `#5D5674` / `#CFC8E4` | Second line of text |
| `outline` | `#878382` | `#7B7876` | `#8C80B3` | Edges of controls |
| `divider` | `#E1DDDB` | `#292624` | `#DAD4EA` / `#30264F` | Separating content |
| `route` | `#5629D8` | `#B4A7FF` | `#5B3DF5` / `#A48CFF` | Your way: route and pickup |
| `location` | `#5629D8` | `#B4A7FF` | `#2E6BE6` | Where you are |
| `surge` | `#FBE8BB` | raised, with a white icon | `#FFE9DE` / raised, orange icon | Something costs more money or time |
| `busy` (new) | – | `#FFC84D` | – / orange | Areas on the map with higher fares |
| `success` | `#105F2C` | `#87E19B` | `#1B6E3C` / `#8FE0AD` | Paid, done, online |
| `danger` | `#7F0A00` | `#FF9587` | `#B3261E` / `#FFB4AB` | Failure, emergency, cannot be undone |
| `on-danger` (new) | white | `#141211` | white / `#1B1430` | Words on a danger surface |

- **Why violet for the way.** Red, amber and green already mean traffic, and water is blue. Violet is free, and it is
  what the approved route used before.
- **Traffic stays as approved:** amber slow, red jam, dark red standstill. "Another road" became greyer, so it does not
  look like the new violet. The map's land, water, parks and roads lose their purple.
- **Why the greys are a little warm.** A trace of warmth keeps them from looking blue beside the red. It is so small
  that you should not notice it.

**How the values were found.** Each was built in OKLCH, a way of describing colour in steps that look even to the eye
[4]. We fixed the hue and strength, then let a script find the lightness that gives the contrast we wanted.

## 6. Measured

| Pair | Before | Now | Needs |
|---|---|---|---|
| Words on the main button, rider; driver | 6.8 | 5.8; 4.6 | 4.5 |
| Main button against the screen, rider; driver | 2.6; 6.8 | 5.8; 4.1 | 3 |
| Words on danger, rider; driver | 6.5; 10.4 | **10.8; 8.8** | 4.5 |
| Quiet text on a raised surface, rider; driver | 6.1; 8.6 | **7.1; 7.6** | 4.5 |
| Danger on a raised surface, rider; driver | 5.8; 8.2 | **9.8; 7.1** | 4.5 |
| Success on a raised surface, rider; driver | 5.5; 8.9 | **7.1; 9.5** | 4.5 |
| Violet on a raised surface, rider; driver | 5.4; 5.1 | **7.1; 7.1** | 3 |
| Outline on the screen, rider; driver | 3.6; 4.9 | 3.8; 4.3 | 3 |

On the driver's dark screen red stands out less than orange did. That is the price of this choice, and the first thing
to try in a real car.

| Pair | Before | Now |
|---|---|---|
| Pickup and slow road | 9, worst 5 | **49, worst 38** (driver: 28, worst 14) |
| Pickup and jam | 14, worst 9 | **38, worst 29** (driver: 26, worst 23) |
| Main button and danger | 23, worst 18 (driver: 15, worst 13) | 17, worst 13 (driver: 20, worst 18). Closer for the rider than with orange, still clear |
| Route and "you are here" | 10, worst 4 | The same colour on purpose; shape tells them apart |
| Danger and success | 26, worst 7 | 23, worst 5 (driver: 23, worst 5). **Still weak**, so an icon and a word are always there |

![Both maps with the new colours, and the same maps as a red-blind eye sees them](colour-map.svg)

## 7. On the real screens

These are the real screens of both apps, drawn by the apps' own screenshot tests from a separate copy of the code. The
tests do not load a map, so that area is empty.

**Rider**

![Four rider screens, before and now](colour-rider.png)

**Driver**

![Four driver screens, before and now](colour-driver.png)

## 8. What follows

1. **Design system** §1, §4 and §5: done with this page.
2. **Figma:** done 2027-01-01, on all pages but the three early studies (0 Look, 0 UX, 1 Cars). The version "Before the
   radish colours" keeps the old state. The same values are in [tokens.json](../../design/figma/tokens.json).
3. **Android:** `design/tokens.json` and small edits in sixteen Kotlin files. The trial copy already did this. All
   screenshots are recorded again and looked at.
4. **Words:** "in the orange area" on D15 becomes "in the violet area".

**To solve**

- "You are here" and the pickup now share violet. Each needs its own shape: a soft ring around the one, a white centre
  in the other.
- The white turn arrow on the driver's violet route relies on its dark edge (white on violet is 2.1 to 1). To try on
  the test drives.
- For people who ask their phone for more contrast: quiet text and outlines become full black or white, and the
  driver's main button gets a white edge. Proposed, not drawn.

**Not tested yet:** a real phone in sunlight and in a dark car, a map with the new colours in the app itself, and real
people with colour blindness.

## 9. Sources

1. Apple, [Color](https://developer.apple.com/design/human-interface-guidelines/color).
2. Apple, [Branding](https://developer.apple.com/design/human-interface-guidelines/branding).
3. Apple, [Dark Mode](https://developer.apple.com/design/human-interface-guidelines/dark-mode).
4. [Why OKLCH](https://hackernoon.com/why-hsl-is-broken-for-design-systems-and-how-oklch-fixes-it), an introduction.
5. App icons in the Malaysian App Store, main colour measured on 2027-01-01: Grab and Bolt green (`#2B9C64` for Bolt),
   Gojek green, inDrive lime, maxim and TADA yellow, Uber black, RedTaxi red `#C82032`, foodpanda pink `#FD2D8B`,
   AirAsia MOVE now mostly dark teal. MyRide and itTaxi, looked at on 2026-12-30, are blue.
