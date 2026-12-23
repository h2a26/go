# Car pictures for Figma and both apps

Our own stylised 3D cars, modelled in `car.html` (a WebGL shader, no libraries). Nothing is traced from another app
or from a maker's design files, and there are no logos or badges. `models.json` is the single source: Figma, the
Android and iOS apps, and the backend's vehicle model catalog (ADR-0020) all use its IDs.

| File | What |
|---|---|
| `models.json` | Models (ID = picture key, make, model, body, segment, seats, the service types it is pictured for, shape), colours, views |
| `car.html` | Renderer. Hash parameters: `view` (`tq`, `side`, `top`), `col` (hex), `half` (zoom), `shadow`, `shape` (JSON) |
| `all.sh [MODEL...]` | Draws every model (or those named) in every colour and view into `out/<model>/<view>-<colour>.png` |
| `render.sh OUT W H PARAMS` | Draws one picture with the local Chrome on a transparent background |

Views: `tq` three-quarter, 480 × 270 (3× a 160 × 90 dp card), for the ride list, the about sheet and the driver card;
`top` from above with the front up, 120 × 204, for map markers rotated to the car's heading.

## Models (launch)

| Service type | Pictured models (lead first) |
|---|---|
| Just Go (`car`) | Perodua Bezza, Perodua Myvi, Proton Saga |
| Standard \| 6 Seats (`car_xl`) | Perodua Alza, Toyota Veloz, Mitsubishi Xpander |
| Standard \| Plus (`car_plus`) | Honda Civic, Toyota Corolla, Mazda 3 |
| Fallbacks by body | `generic-sedan`, `generic-hatch`, `generic-mpv`, `generic-suv` |

Colours: white, silver, grey, black, red, blue, brown, green (the driver's fixed colour list; "Other" has no
picture). Shapes are likenesses at icon size: length, height, wheelbase, roof and boot, not exact replicas.

## Adding a model or colour

1. Add an entry to `models.json` (copy the closest model's `shape`; lengths are in units of about 1.1 m).
2. `./all.sh <id>`, look at the pictures, adjust the shape, repeat.
3. Add the model to the vehicle model catalog with `has_picture = true`, and publish `out/<id>/` (below).

## How the apps get them

- **Served.** Production publishes `out/` to S3 behind CloudFront at `cars/v<version>/<id>/<view>-<colour>.png`
  (immutable, cached for a year). The rider and driver APIs return picture keys, never URLs, so a new model needs no
  app release.
- **Bundled.** Each app ships every service type's cars in white, and the four fallbacks in all eight colours and both
  views (73 files, 2.8 MB), so the ride list, the map and any assigned car draw at once and offline, each in its own
  colour. Android: `:core:designsystem` `assets/cars/<id>/<view>-<colour>.png`, copied by its `tools/sync-design.sh`;
  iOS: an asset catalog with the same names.
- **Choosing a picture** (SVC-FR-08): the model's own picture in the car's colour; else its body's fallback in that
  colour; else none. Both apps implement this once, in a `CarPicture(key, body, colour, view)` component.
