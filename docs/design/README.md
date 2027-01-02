# App design

How the rider app (**Go**) and the driver app (**Go Driver**) look and flow, for Android now and iOS later. These
documents are shared, so they live with the platform docs. Each app repository adds only what is specific to its
platform and links here.

| Document | Owns | Status |
|---|---|---|
| [research.md](research.md) | What Grab, Bolt and inDrive do, what platform guidance asks, and what we take from it | Approved 2026-12-19 |
| [ux.md](ux.md) | The UX rules and the journeys both apps follow | Approved: rules 1–9 on 2026-12-09, the rest on 2026-12-19 |
| [screens.md](screens.md) | The only list of screens: ID, requirement, endpoints, whether the backend can serve it, states | Approved 2026-12-19 |
| [design-system.md](design-system.md) | Colour roles, type, spacing, components, map, motion and wording | Approved 2026-12-19 |
| [brand.md](brand.md) | The new name: three searches, the tests, and the choice | **Radish**, chosen by the owner 2026-12-31 |
| [logo-radish.md](logo-radish.md) | The Radish logo: the plant, how Apple and Google work, the mathematics, both app icons | **Approved: version B**, 2027-01-01. The word beside it is proposed |
| [logo.md](logo.md) | The hornbill logo | Rejected 2026-12-30, kept as history |
| [colour.md](colour.md) | The colours of both apps, from the radish: the red main button, one job for each colour, measured and shown on real screens | Approved 2027-01-01 |
| [App prototype](../06-delivery/app-prototype.md) | The Figma file, how it is built and its stages | Stages 1 and 2, and the first-release screens of stage 3, approved 2026-12-20 |

## Which document wins

1. An **FSD** says what the app must do. If a design needs different behaviour, the FSD changes first.
2. **ux.md** says how a screen helps people do it. It wins over the look.
3. **Figma** says how it looks and moves.
4. The **app repository** says how it is built on that platform.

The contracts in `api/openapi` say what data a screen can have. A screen that needs more is marked in
[screens.md](screens.md), and the backend gets a task.

## Order of work for a screen

1. The requirement exists in an FSD, with its rules and amounts.
2. The screen has a row in [screens.md](screens.md), with its states.
3. It is drawn in Figma from shared components, under the name in that row.
4. It passes the checks in [ux.md §8](ux.md#8-done-means).
5. The owner approves its flow in Figma, and the date is recorded in the stage plan.
6. The app's technical spec gets the frame link. Only then is the screen coded.

**Changing an approved screen:** a wording or spacing fix needs no new approval. A change to a flow, an amount shown, a
main action or a state goes back to step 1, 2 or 3, whichever it touches.
