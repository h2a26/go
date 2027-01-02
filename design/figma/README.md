# Saved from Figma

The approved design, copied here because Figma's free plan keeps history for only 30 days. Figma stays the source; these
files are the record of what was approved.

| What | Holds | Approved |
|---|---|---|
| [tokens.json](tokens.json) | Colours and their roles, text styles, spacing, corner sizes, shadows | Stage 1, 2026-12-20; **colours 2027-01-01** |
| `rider/` | 49 images: 12 core screens with R10, R14 and R28, their states, and checks at 200 %, in Malay and in Chinese | Stage 2, 2026-12-20 |
| `driver/` | 47 images: 11 core screens with D16, D22 and D31, their states, and the same checks | Stage 2, 2026-12-20 |
| `rider/r20` to `r22`, `r27`, `r13-…-update-after-this-trip` | 24 images: account menu, payment methods, balance to pay, update; the same checks | Stage 3, first release, 2026-12-20 |
| `driver/d27`, `d30`, `d21-…-update-after-this-trip` | 14 images: account menu, update or signed out; the same checks | Stage 3, first release, 2026-12-20 |

- **The images show the colours before 2027-01-01** (orange and purple). Figma has the new ones; the layout is the same.
- **Names** follow the frames in Figma: screen ID, name, state. `200` means the phone's largest text, `malay` and
  `chinese` are drafts until a native reader approves them.
- **R07** has no plain frame: its main one is `r07-choose-a-ride-surge.png`.
- **Size:** one pixel per dp, 412 by 915 for a phone, 673 by 841 for a foldable. For exact sizes, use Figma.
- **Not the truth about behaviour:** that is the FSDs. What the backend cannot supply yet is in the
  [screen list](../../docs/design/screens.md#3-what-the-core-flow-still-needs).
- **`driver/d23-collect-cash-finalising.png`** shows a proposal
  ([U3](../../docs/design/ux.md#5-decisions-for-the-owner)), not a decision.
- **To update:** after an approval, export the frames again and replace the folder.
