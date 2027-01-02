# Logo: the radish

| | |
|---|---|
| Status | Mark: **approved, version B** (owner, 2027-01-01). Word beside it (§5): **proposed** 2027-01-01, waits for the owner |
| For | **Radish**, the name the owner chose on 2026-12-31 ([brand](brand.md)), with the small red radish as its picture |
| Before | First radish: rejected, too much like a cartoon. Second: rejected, does not feel like Apple's logo (both 2027-01-01). Earlier: letters, roads and the [hornbill](logo.md) |
| Colours | Decided on their own page: [colours](colour.md) |

![The mark, both app icons, one colour, and small sizes](logo-radish.svg)

## 1. The idea

**One heavy radish.** A round ball with a short root, and one group of three leaves floating just above it. Two pieces,
one gap, one colour. No car, road, pin or letter. Apple draws an apple, not a computer.

**Rider: the whole radish. Driver: the same radish, cut open**, white inside with a thick red skin. The difference is in
the shape, so it also works in one colour.

**Why the second drawing did not feel like Apple's.** We measured both, Apple's from a common vector
copy of its mark:

| | Apple's mark | Second radish | Third radish |
|---|---|---|---|
| Pieces | 2 | 4 | 2 |
| Share of the largest piece | 95% | 41% | 63% |
| Length of the outline, against a circle of the same area | 1.4 times | 2.5 times | 1.7 times |

A heavy shape with one small detail feels calm and sure. Four pieces with thin cuts feel like an ornament.

![The three drawings, sharp and blurred](logo-radish-parts.svg)

### How tall are the leaves? The owner chose B

Tall leaves and Apple's weight pull in opposite directions: the taller the leaves, the smaller the ball in an app icon.

![Three leaf heights](logo-radish-choice.svg)

| | Leaves above the ball | Share of the ball | Feels like |
|---|---|---|---|
| A | 1.3 ball-heights | 51% | A radish from the garden |
| **B, chosen** | **1 ball-height** | **63%** | Both |
| C | 0.75 ball-heights | 77% | Closest to Apple's weight |

## 2. The radish itself

| Fact | What it means for the logo |
|---|---|
| The leaves grow in a rosette: all from one point at the top of the root [1] | All three leaves start at one point and open like a fan |
| Each leaf has one big round end and small lobes lower down [1] | Simplified to a full leaf with one point. Round ends joined together looked like broccoli |
| Small red kinds have leaves of about 13 cm on a root of up to 2.5 cm [1] | The leaves must be at least as tall as the ball |
| The skin is red and the flesh is usually white [1] | The driver's icon: cut open, a white middle with a red ring |
| It is ready about three to four weeks after sowing [1] | Nothing to draw, but a good story for a young company |
| The name comes from Latin *radix*, "root" [2] | The root stays in the picture, short and straight |

**Where it comes from is not settled.** Wikipedia says scientists tentatively place its origin in Southeast Asia [1].
Other sources say China, western Asia or the eastern Mediterranean. So we must not advertise "a plant from here".

**The owner's photo, measured.** The photo is not in this repository, because we do not know who owns it.

| In the photo | In the mark |
|---|---|
| The leaves rise 3.2 times the height of the ball | Once. The first drawing had about half, the second one and a half |
| The leaves are 3.4 times as wide as the ball | About 0.9 times |
| The stems leave the ball at one narrow point | The leaves open like a fan from a narrow foot |
| The leaves differ in height, and the front one leans a little right | The same: three heights, and the whole group leans 8° to the right |

**Why not the full 3.2 times?** In a square app icon the ball would then be under a quarter of the height, too small to
see that it is a radish.

## 3. How Apple and Google work, and what we took from it

| What they did | What we did |
|---|---|
| **Apple.** Rob Janoff drew many apples to find a silhouette that anybody recognises. The bite came later, so that nobody takes it for a cherry [3] | 48 sketches in black only. The root and the leaves do the work of the bite: no cherry or tomato has them |
| **Apple.** One simple shape; the logo works in one colour | Two pieces, one colour from the start |
| **Google, 2015.** Started from the essence, with simple geometric forms, then tested at many sizes and weights [4] | Ball, root, leaves. Every leaf edge is one plain circle arc. Tested down to 16 px |
| **Google, 2015.** The G is corrected by eye where the circle meets the bar [4] | The ball is 2% wider than high, and its turn into the root is set by eye |
| **Google.** A heavier G for small sizes [4] | A sturdier drawing below 32 px |
| **Google.** The squint test: blur the logo and see if it is still recognised [5] | Passed: the ball and the three leaves stay visible (picture in §1) |

**Tried and dropped:** a slice cut from the ball, a white root tip, four and five leaves, no root, leaves sunk into the ball
(looks like a lotus flower), and leaves all bent one way (looks like a flame).

## 4. The mathematics

![The circles behind every edge](logo-radish-construction.svg)

1. **Everything comes from the ball.** The leaf edges are parts of circles with 1, 1¼ and 2 times the ball's radius.
2. **The leaves rise exactly one ball-height** above the ball.
3. **One gap**, 12 units, exactly parallel to the ball, so the leaves seem to belong to it.
4. **The ball and root are one line** whose bend changes as little as possible: a minimum-variation curve [6]. There is no
   kink where the ball turns into the root.

| Check on the finished file | Result |
|---|---|
| Pieces of curve | 25: ball and root 18, leaves 7. The second drawing had 34 |
| Wanted corners | 8: three leaf tips, two valleys, two at the foot of the leaves, and the root's tip |
| Largest kink at the other joints | Less than 0.001° |
| Largest jump in the bend at those joints | Less than 0.01% of the tightest bend |
| Largest distance from the calculated line | About 0.12 units, 0.03% of the height |

**Chosen by eye, not by formula:** where the tips are, how far the leaves lean, and how the ball turns into the root. The
simple radii were picked because they looked the same as our free choice. **There is no golden ratio**, and we found none in
Apple's small web logo either ([brand §10](brand.md#10-for-the-logo-the-mathematics)).

## 5. The word

![The word beside the mark, on three grounds, in five sizes, and what we did not choose](logo-radish-words.svg)

**The radish stands on the line like a letter.** Its ball is exactly as tall as the small letters, its leaves rise like
the "d" and the "h", and its root hangs below the line.

| | Measure, when the ball is 204 high |
|---|---|
| Small letters | 204, the ball. Round letters go 3 over the lines, or they would look smaller |
| Round part of "a" and "d" | The ball's own circle, radius 102 |
| Strokes | 50 upright, 43 level. Equal strokes look thicker when they lie down |
| "R", and "d" and "h" | 284 and 300 |
| From the ball to the "R" | 72 |
| Free space around the logo | At least 102, half the ball |
| Smallest size | 14 px high; the sturdier mark below 32 px |

The letters are our own drawing, so there is no font licence to keep. **Not chosen:** the same word in small letters
(reads as the vegetable, not a name), and ready-made letters (too heavy beside the mark, and anybody can use them).

The mark alone stays the logo: app icon, start screen, notifications. The word joins it where people do not know us yet:
the shop page, the website, paper, a car's door. Neither app shows it before the rename (§9, step 7).

## 6. The files

| File | For |
|---|---|
| [logo-radish-mark.svg](logo-radish-mark.svg) | The mark, version B |
| [logo-radish-mark-driver.svg](logo-radish-mark-driver.svg) | The cut-open radish |
| [logo-radish-mark-small.svg](logo-radish-mark-small.svg) | Below 32 px: gap 18 instead of 12, thicker root |
| [logo-radish-mark-driver-small.svg](logo-radish-mark-driver-small.svg) | The same, cut open, with a thicker ring |
| [logo-radish-lockup.svg](logo-radish-lockup.svg) | Proposed: mark and word side by side, with the free space |
| [logo-radish-lockup-stacked.svg](logo-radish-lockup-stacked.svg) | Proposed: mark above the word, for square places |
| [logo-radish-word.svg](logo-radish-word.svg) | Proposed: the word alone |

In an app icon the circle around the mark is about 58 dp across. That fits Android's safe 66 dp. The Android apps draw
their icons, start screens and notification pictures from these files at build time.

## 7. Does somebody have it already?

On 2027-01-01 we looked at twelve App Store icons of apps named Radish or Turnip. None is the same. The closest two: a
habit tracker (a round pink radish, a gap, and a tick for leaves) and a turnip cooking app (three small leaves on a white
turnip).

**Not checked:** pictures in the trademark registers; TMview refused our computer. A round radish with three leaves is a
simple picture, so somebody may well have something near it. A lawyer should search the picture together with the name.

## 8. Risks

1. **The simpler the mark, the more likely somebody has a similar one.** See §7.
2. **In black it can be read as a turnip or a beetroot.** The red and the name beside it settle that. We should test it
   with people.
3. **Red.** Red also means danger. So radish red is used only for the logo and the one main button, and danger has its
   own darker red with an icon and words ([colours](colour.md) §3). RedTaxi uses almost the same red; only
   the shape sets us apart.
4. **Many people here know the long white *lobak putih*.** The picture answers that. The name alone does not.
5. **Part of what Apple's logo makes us feel comes from fifty years of products**, not from the drawing. No new logo has
   that on its first day.

The red `#C8103C` on white has a contrast of 5.8 : 1, in both directions.

## 9. Steps

| # | Step | Who decides |
|---|---|---|
| 1 | Choose the mark: **done, B**, 2027-01-01 | Owner |
| 2 | Colours of both apps, starting from the radish. **Approved 2027-01-01**: [colour.md](colour.md) | Done |
| 3 | The word "Radish" beside the mark: **proposed** (§5), and drawn on the Figma page "8 Logo" with the marks, icons and start screens | Owner |
| 4 | Show it to about 12 people: what do you see, and what do you remember the next day? | – |
| 5 | Lawyer: name and picture, before anything is public ([brand §9](brand.md#9-still-to-do)) | Owner |
| 6 | Icons in both Android apps: **done**, 2027-01-01, with the start screens. They are generated from these files, so go-android still has no XML of its own for them | – |
| 7 | Rename "Go" and "Go Driver" in the apps and documents | Owner |

## 10. Sources

1. [Radish](https://en.wikipedia.org/wiki/Radish), Wikipedia.
2. [Radish](https://www.merriam-webster.com/dictionary/radish), Merriam-Webster.
3. [Interview with Rob Janoff](https://9to5mac.com/2018/03/26/interview-apple-logo-designer-rob-janoff/), 2018.
4. [Evolving the Google Identity](https://design.google/library/evolving-google-identity/), Google Design, 2015.
5. [When a New G Passed the Squint Test](https://design.google/library/google-logo-brand-gaja-sidrys-caple), Google Design.
6. Moreton, [Minimum Curvature Variation Curves, Networks, and Surfaces](https://www2.eecs.berkeley.edu/Pubs/TechRpts/1993/5219.html),
   Berkeley, 1993.
