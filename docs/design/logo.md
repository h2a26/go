# Logo: the hornbill

| | |
|---|---|
| Status | **Rejected by the owner on 2026-12-30.** Kept as history. The work goes on in [brand.md](brand.md) |
| For | **Go** (riders) and **Go Driver**, on Android now and iOS later |
| Goes with | [Colour](colour.md): the logo's colours and the apps' colours are one decision |
| Before | Two rounds of letters and roads in a circle (A to F) were rejected on 2026-12-30: correct, but nobody's |

![The hornbill as an icon, on a phone, in one colour and small](logo-hornbill.svg)

## 1. The idea

**One bird, one crown.** The mark is the head of a rhinoceros hornbill, *burung enggang*, Malaysia's national bird and
the state bird of Sarawak [1]. It looks ahead and leans forward: go.

- **It is from here.** A foreign ride app could not use it and mean it.
- **It already wears our colours.** The bird is mostly black, with a dark orange to red crown [2].
- **It fits the work.** While the female nests, the male is reported to bring food dozens of times a day [3]. He goes
  out, and he comes back.
- **It has a name in one word.** "The hornbill app" is easy to say to a friend. "The G in a circle" is not.

## 2. What we learned from Apple, and what we did with it

We follow the way Apple works, not the way its logo looks.

| Apple | Here |
|---|---|
| Rob Janoff studied real apples until he had one clear outline [4] | One outline: head and bill in a single line. **We have not yet worked from photographs of real birds**; that is step 2 |
| **The bite** is there so nobody takes the apple for a cherry [4] | **The crown (casque) is our bite.** Without it, this is any bird. See the picture below |
| Icons: one idea, few filled shapes, no thin lines, words only if essential [5] | Two filled shapes and an eye. No letter, line, gradient or shadow |
| The same main features in light, dark and one-colour versions [5] | The outline never changes. Only the colours swap |
| The brand steps back for the content [6] | The logo is on the icon, notifications and the first screen, and nowhere else in the apps |

![With the crown, without it, and the rival idea](logo-compared.svg)

## 3. How it is built

![The circles behind the mark](logo-hornbill-construction.svg)

Seven circles draw every edge, with one gap of 5 between head and crown. All radii come from one row: 5, 8, 21, 34, 55,
89, 144. In that row each number is about 1.618 times the one before, which is the **golden ratio**. Head and bill join
where their circles touch, so there is no kink.

**What the golden ratio does here.** It gives one family of curves, so nothing is arbitrary. It does not prove beauty:
a study with simple shapes found no effect [7], and Janoff's account of the Apple logo does not mention it [4]. **Where
the eye and the ratio disagree, the eye wins.** It already did: a shorter bill (89 and 55) fitted the row just as well
but looked like a rooster, so it was dropped.

| Detail | Decision |
|---|---|
| Position | Moved a third of the way from the middle of its circle towards its centre of weight, so it looks centred |
| Size | 56 dp across in the 72 dp that shows, inside Android's safe 66 dp |
| Small version | Under about 30 dp the gap grows from 5 to 11 and the eye from 5 to 8. At 22 dp that is 1.5 and 2.1 dp |
| Draft outline | [logo-hornbill-mark.svg](logo-hornbill-mark.svg) |

## 4. Two apps, one bird

| | Go | Go Driver |
|---|---|---|
| Icon | Black bird on ivory: day | Ivory bird on black: the driver's dark screens |
| One colour (notifications, themed icons) | The bird | The bird **cut out of a solid plate** |

The crown is orange in both. The plate matters: in one colour, swapped colours alone make both apps look the same.

## 5. The evidence

The strongest study we could read rated 195 logos in ten countries, Singapore and China among them, not Malaysia [8].

| Finding | The hornbill |
|---|---|
| Natural, round shapes that show something real are liked more and recognised better, everywhere | The main reason to leave letters behind |
| They also cause fewer false memories ("I have seen this before") | For us, unlike rounds one and two |
| Balance and symmetry are liked more | **Partly against us:** the bird faces one way. It is balanced by eye (§3) |
| Richer logos are liked more, most of all in Asia | Better than a letter, still simple |

**What it does not say:** "ride". Another study found that logos which show what a company does help new brands [9]. So
at first the store name and pictures must say "rides" in words.

**Other ideas**

| Idea | Why not |
|---|---|
| Pickup circle to drop-off square, from our own map | The best rival: it says "ride". But it looks like many route symbols, and means nothing until explained |
| Moon kite (*wau*) | Known here, but strongly tied to aviation. We expect a conflict with Malaysia Airlines; not checked |
| Hibiscus, tiger | Common symbols here, so easy to mix up. Our judgement, not measured |

## 6. Risks

1. **It is a sacred figure.** For the Iban people, *kenyalang* stands for Sengalang Burong, their god of war [1]. We draw the
   living bird, never the carved figure or its patterns, make no jokes with it, and **ask people from Sarawak, Iban
   people among them, before it is public**. If they say no, we stop.
2. **Others use hornbills.** The Sarawak state crest, Sarawak public bodies and
   [Hornbill Skyways](https://dayakdaily.com/a-leap-of-faith-hornbill-skyways-bold-move-into-the-og-sector), an
   aviation company. We found no ride app with one, but nobody has searched the register.
3. **It may still be read as another bird.** Only a test with people can tell (step 3).
4. **The name is a bigger risk than the picture.**
   [GoCar Malaysia](https://apps.apple.com/us/app/gocar-malaysia/id1098123088) rents cars by app in the same cities, and
   Gojek calls its car service GoCar. **JustGO Malaysia**, a highway app, was among the top free apps on 2026-12-30,
   and our cheapest ride is called "Just Go". A lawyer should check the names and the mark at MyIPO.

## 7. Steps

| # | Step | Who decides |
|---|---|---|
| 1 | Choose: the hornbill, the rival, or neither | Owner |
| 2 | Draw it in Figma, page "8 Logo": corrected against photographs of real hornbills and by eye, tips softened, and the word "Go" beside it | Owner picks one of three |
| 3 | Test: every size and mask, sunlight, beside other ride apps. Ask five or more people what they see, and the next day what they remember. Ask people from Sarawak | – |
| 4 | Lawyer checks the names and the mark, before anything is public | Owner |
| 5 | Write the rules into the [design system](design-system.md): clear space, smallest size, what not to do | Owner |
| 6 | Build it into both apps (§8) | – |
| 7 | Store pictures, when a release is near | Owner |

## 8. In the Android apps

Neither app has an icon today: Android shows its robot, and notifications use Android's stock symbols.

| Piece | Needs |
|---|---|
| App icon | Adaptive: background and foreground of 108 × 108 dp, the mark inside the middle 66 × 66 dp, and a one-colour layer for themed icons (Go Driver with its plate) |
| Notifications | A white symbol on nothing, 24 dp, small version, in place of the four stock symbols |
| Opening screen | Android 12 and later shows the app icon by itself; we only choose the colour behind it |
| Inside the apps | The mark as an `ImageVector` in `:core:designsystem`; on D01 and the rider's first screen |
| Test builds | The same icon with a small mark, so a local build is never taken for the real app |
| Google Play | 512 × 512 px PNG, full square, at most 1 MB; feature graphic 1024 × 500 px [10] |

**A rule to change first:** go-android allows only the six XML files that Android itself needs (app conventions §1.1).
Android reads an adaptive icon only from XML, so step 6 adds the icon files to that list, with the reason. Layouts,
themes and screens stay without XML.

## 9. Sources

1. [Rhinoceros hornbill](https://en.wikipedia.org/wiki/Rhinoceros_hornbill): national bird, state bird, state crest and
   the Iban meaning. Search summary only.
2. [Animal Diversity Web](https://animaldiversity.org/accounts/Buceros_rhinoceros), on its colours. Search summary only.
3. [WHYY](https://whyy.org/segments/in-quest-for-fidelity-a-model-from-the-animal-kingdom), on feeding at the nest.
   Search summary only.
4. [Interview with Rob Janoff](https://9to5mac.com/2018/03/26/interview-apple-logo-designer-rob-janoff/), 2018.
5. Apple, [App icons](https://developer.apple.com/design/human-interface-guidelines/app-icons).
6. Apple, [Branding](https://developer.apple.com/design/human-interface-guidelines/branding).
7. Friedenberg, [Aesthetic judgment of triangular shape](https://pmc.ncbi.nlm.nih.gov/articles/PMC3485848), 2012. It
   lists earlier studies for and against the ratio.
8. Van der Lans and others, [Cross-National Logo Evaluation Analysis](https://repub.eur.nl/pub/13181), 2009.
9. Luffarelli and others,
   [Let the Logo Do the Talking](https://westminsterresearch.westminster.ac.uk/item/qqv8q/let-the-logo-do-the-talking-the-influence-of-logo-descriptiveness-on-brand-equity),
   2019. Summary only.
10. Android: [adaptive icons](https://developer.android.com/develop/ui/compose/system/icon_design_adaptive),
    [Play icon](https://developer.android.com/distribute/google-play/resources/icon-design-specifications).
