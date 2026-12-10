# Tokens, type and density

## Contents

- Tokens
- Type and density

## Tokens

Colour, frame and rhythm come from ftlui's tokens, the `--ftl-*` custom properties. The page links `ftlui/tokens.css` so they exist before the script runs, and the library installs the same values when it loads. `style.css` adds only what ftlui has no word for, in the `:root` block at its top: the two prose fonts, the type sizes, and the hover and selected tints.

- **Surfaces.** `--ftl-space` is the page behind everything. `--ftl-surface` is a panel, `--ftl-surface-raised` a control or the owner's message, `--ftl-surface-sunken` a well: the top bar, inputs, code, a brief. `--ftl-surface-event` is the blue-black of a decision.
- **Lines.** `--ftl-line` is the bright hull border of a panel or a control. `--ftl-line-dim` is every quieter line: dividers, wells, unlit things. A bright border belongs to ftlui's own frames; the page's own lines are dim.
- **Text.** `--ftl-text` and `--ftl-text-dim`. Dim is for hints, labels and metadata, and still has to be readable.
- **Signals.** `--ftl-green` merged or ready, `--ftl-ion` and `--ftl-blue` in progress and links, `--ftl-yellow` waiting, `--ftl-red` stuck or destructive, `--ftl-accent` (amber) for what needs the owner, hover, selection and focus.
- **Overriding a token.** ftlui installs its tokens after the page's stylesheets, so a value set on `:root` in `style.css` loses. Set an override on `body` or on the element that needs it, as the page does for `--ftl-font-mono` and for the font of a prose field.
- A second palette is one of ftlui's themes, set with `data-ftl-theme` on `<html>`. No rule in `style.css` should need to change for it.

## Type and density

Four faces, bundled as woff2 and served from the embedded assets. Never a font from another host, and never a silent fallback to a system font.

| Face | Token | Used for |
| --- | --- | --- |
| Jersey 10 | `--ftl-font-display` | Headings, panel tabs, buttons, labels, badges. Always capitals, tracked by `--ftl-label-tracking`. |
| Pixelify Sans | `--ftl-font-body` | The rest of the chrome: sidebar rows, hints, unit names, decision options, legends. Sentence case. |
| Instrument Sans | `--font-prose` | Everything someone wrote: messages, questions, detail, briefs, markdown, activity summaries. |
| JetBrains Mono | `--font-code` | Identifiers, commits, paths, code, timestamps in the activity log. Zero is slashed and ligatures are off. |

- Capitals belong to the display face only. Body chrome and prose are sentence case, and so is every string in the markup and script: the stylesheet makes the capitals.
- Prose is about 15px with generous line height, capped at about 70ch. Tables and code may be wider and scroll inside their own box.
- A text field a person writes prose in takes the class `prose-field`, which sets it in the sans. A field for a short value such as a name or a path stays in the pixel face.
- Inputs are 16px on touch devices so browsers do not zoom, and touch targets are 44px on phones.
- Numbers that line up or change use tabular figures.
- Metadata is laid out, not strung together. Use label and value pairs, a small grid, or a row of separate elements with a gap. Never join fields with a separator character.
