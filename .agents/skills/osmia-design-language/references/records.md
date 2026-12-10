# Foundations records

Each entry gives the pick and the reasons. A later change updates the record here with the file it describes.

## Contents

- The ftlui build
- Font picks
- Colour picks

## The ftlui build

`internal/web/ftlui/ftlui.js` is ftlui's standalone build: the library with Lit inlined, so the page loads one module and needs no bundler or import map. `internal/web/ftlui/tokens.css` is the library's token sheet. Both are copied in unchanged, are embedded in `web.go`, and are served as `/ftlui.js` and `/ftlui-tokens.css`. `LICENSE` beside them is ftlui's (Apache 2.0) and `LIT-LICENSE` is Lit's (BSD 3-Clause).

- Source: `https://github.com/kpenfound/ftlui` at commit `88dead4`, package version 0.1.0.
- Shipped files: `ftlui.js`, 93,594 bytes, SHA-256 `a9d42be1bf908619199a5ef5a2869553bc267488dae9bb4828b62d6c3d19a364`; `tokens.css`, 2,966 bytes, SHA-256 `26ed2084980533694546e7c712b6a7ed7a62a996972debcd14a0bf8abca80735`.
- To refresh: in an ftlui checkout run `pnpm install` and `pnpm build`, copy `dist/ftlui.standalone.js` to `internal/web/ftlui/ftlui.js` and `dist/tokens.css` to `internal/web/ftlui/tokens.css`, and update the hashes here.
- The page's policy is `style-src 'self'`. ftlui styles its elements with constructable stylesheets and sets dynamic styles through the CSS object model, which the policy allows. A build that writes a `style` attribute would show as a policy error in the console and an unstyled part.
- The `web-lint` check does not read the copied files.

## Font picks

All four fonts are woff2 files, subset to Latin. They live in `internal/web/fonts/<family>/` beside their `OFL.txt`, are embedded in `web.go`, and are served as `font/woff2` under `/fonts/`. The content-security policy allows `font-src 'self'`. Together they weigh about 130 KB, inside the 200 KB budget. `@font-face` uses `font-display: swap`, and each stack ends in a generic family only for the instant before the file arrives. ftlui names a third pixel face, VT323, for its mono; the page points `--ftl-font-mono` at JetBrains Mono instead and does not ship VT323.

- **Display: Jersey 10.** ftlui's display face: a condensed pixel face for headings, panel tabs, buttons and labels, always in capitals. Licence: SIL Open Font License 1.1.
  - Source: `https://raw.githubusercontent.com/google/fonts/1179807583d55291a13604e30b6affd988d08bb4/ofl/jersey10/Jersey10-Regular.ttf`. Upstream TTF SHA-256 `db9cbd091617048a145d249daa2b815fe7083be6ab66ac26626e21a4e01c3e82`.
  - Shipped file: `fonts/jersey-10/Jersey10-Regular.woff2`, 16,852 bytes, SHA-256 `0a53be7c1a60b580aff0440ed3f598d445648e5e0f7d162b890875021a9e3172`.
  - Licence file: `fonts/jersey-10/OFL.txt`, SHA-256 `436d5836064cec796c7ddde6fb4faeabdb6f2f17443a24a30d0c38b75d13f922`.
- **Chrome body: Pixelify Sans.** ftlui's body face: a rounder pixel face that stays legible in sentence case, for sidebar rows, hints, unit names and decision options. Licence: SIL Open Font License 1.1.
  - Source: `https://raw.githubusercontent.com/google/fonts/1179807583d55291a13604e30b6affd988d08bb4/ofl/pixelifysans/PixelifySans%5Bwght%5D.ttf`. Upstream TTF SHA-256 `9ba86cd010a4de309d263ceff8e8044092c9db7efda869620cb9ff1c4389e8a5`.
  - Shipped file: `fonts/pixelify-sans/PixelifySans-Variable.woff2`, 12,684 bytes, SHA-256 `d90a0b48c5326d2eb7fdeacbaa077fa517198d451d1fc94fe4bb6ea44cde19c6`. Axis kept: weight 400 to 600.
  - Licence file: `fonts/pixelify-sans/OFL.txt`, SHA-256 `b66ba46f511a851ab09998b5a5a9fdbb102545a3864cb993095e1745996873a7`.
- **Prose: Instrument Sans.** A grotesque with a narrow, slightly technical cut and a width axis, so it reads as a tool rather than a marketing page and sits calmly beside the pixel faces. It stays legible at 14px in dense rows, has real semibold and tabular figures, and is not one of the reflex families. Licence: SIL Open Font License 1.1.
  - Source: `https://raw.githubusercontent.com/google/fonts/cc39c4c2c304bc368c9b7c311ea2bcc6013299fe/ofl/instrumentsans/InstrumentSans%5Bwdth%2Cwght%5D.ttf` (google/fonts at commit `cc39c4c2c304bc368c9b7c311ea2bcc6013299fe`, upstream project `https://github.com/Instrument/instrument-sans`, font file as published there, copyright 2022). Upstream TTF SHA-256 `b24f1812584816958afcf22e22d08e44318c5e51651e25d2438efdde389b33b1`.
  - Shipped file: `fonts/instrument-sans/InstrumentSans-Variable.woff2`, 66,424 bytes, SHA-256 `a31b722ba8808d930152087b16a164f047a26608cf49eb515d86f3aac8323b93`. Axes kept: weight 400 to 700 and width 75 to 100. Features kept: kern, liga, tnum, case, locl.
  - Licence file: `fonts/instrument-sans/OFL.txt`, SHA-256 `9e27a72ed30eb49a08678f6a5d6ed98ec7ba5368f541637ee0683ec9134ef966`.
- **Mono: JetBrains Mono.** Built for reading code at small sizes, with tall x-height and open letterforms. The 0/O and 1/l test passes: with the `zero` feature on, the zero is slashed and the capital O is plain; the 1 has a flag and a foot, the l has a curved tail, and the capital I has serifs, so each pair is different at 14px. Every mono rule in `style.css` sets `font-feature-settings: "zero" 1` and turns ligatures off, so IDs and hashes read as typed. Licence: SIL Open Font License 1.1.
  - Source: `https://github.com/JetBrains/JetBrainsMono/releases/download/v2.304/JetBrainsMono-2.304.zip`, version 2.304, file `fonts/variable/JetBrainsMono[wght].ttf`. Upstream TTF SHA-256 `662a196d58f1183bf2d77428b6d5283fe3f45161ab021bea4036bc98e5cac016`; release zip SHA-256 `6f6376c6ed2960ea8a963cd7387ec9d76e3f629125bc33d1fdcd7eb7012f7bbf`.
  - Shipped file: `fonts/jetbrains-mono/JetBrainsMono-Variable.woff2`, 33,340 bytes, SHA-256 `9e6a4ced86e830a95b95b83bd4a89f87b023da102bc9cf53e0a8a472f9fd244d`. Axis kept: weight 400 to 700. Features kept: zero, calt, ccmp, locl.
  - Licence file: `fonts/jetbrains-mono/OFL.txt`, SHA-256 `30f0c136e3c88e422d0791acd97238870f9054a9729bc34cf2ff0d4ed8cac4ad`.
- **How the files were made.** The sans and the mono: fontTools 4.68 with brotli, `fonttools varLib.instancer <ttf> wdth=75:100 wght=400:700` (mono: `wght=400:700` only), then `pyftsubset --unicodes="U+0020-007E,U+00A0-024F,U+0259,U+02BB-02BC,U+02C6,U+02DA,U+02DC,U+1E00-1EFF,U+2010-2015,U+2018-201E,U+2020-2022,U+2026,U+2030,U+2039-203A,U+20AC,U+2122,U+2190-2193,U+2212,U+2215,U+25B8,U+25BE" --flavor=woff2` with the layout features listed above. The pixel faces: fontTools 4.69.1 with brotli, `fonttools varLib.instancer <ttf> wght=400:600` for Pixelify Sans only, then `pyftsubset --unicodes="U+0020-007E,U+00A0-024F,U+2010-2015,U+2018-201E,U+2020-2022,U+2026,U+2190-2193,U+2212" --flavor=woff2 --layout-features=kern,liga,locl`.
- Inline `style` attributes are blocked by the page's policy (`style-src 'self'`), so a test that needs a size sets it through the CSS object model.

## Colour picks

The palette is ftlui's default theme, unchanged, read through the `--ftl-*` tokens. Its values live in `internal/web/ftlui/tokens.css`. The page adds two translucent white tints in the `:root` block of `style.css`, for a hovered row and a selected one, and no other colour. A check fails if a rule outside `:root` holds a literal colour.

- **Why the default theme.** Its grey hull, white frame line and amber accent are the look the library was drawn for, and amber is free to mean one thing here: the owner. The `ion` theme was passed over because its accent is the same blue the page uses for work in progress.
- **What each signal means on this page.** Green: merged, live, the primary action. Ion blue: in progress, links, the recommended option. Yellow: waiting. Red: stuck, lost, destructive. Amber: needs you, hover, selection, focus.
