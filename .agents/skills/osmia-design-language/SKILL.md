---
name: osmia-design-language
description: Defines Osmia's design language for the web page in internal/web, covering the ftlui components and which one each part of the page uses, tokens, type, decision cards, the units meter, the Overview, Conversation, Activity and Documents tabs, banned defaults, and the quieter, distill and polish passes. Use when building, changing or reviewing any page in internal/web, including CSS, markup and page copy.
---

# Osmia design language

The page is a ship's console for an owner who keeps it open all day. It is built from [ftlui](https://github.com/kpenfound/ftlui), a library of custom elements after the starship interface of FTL: hull-plate panels with a folder-tab heading, outline buttons, stacked power bars and numbered event choices. Whatever needs the owner leads: decision cards and the conversation.

The look has two voices, and keeping them apart is what makes the page readable:

- **Chrome** is everything the console says about the work: panels, headings, tabs, buttons, labels, badges, meters, the sidebar. It is set in the pixel faces, with headings and labels in capitals.
- **Prose** is everything a person or an agent wrote: messages, briefs, decision questions and their detail, markdown, activity summaries. It is set in a plain sans, with a real mono for identifiers and code.

The page is dark only, in vanilla HTML, CSS and JS with no framework, build step or Node dependency. ftlui arrives as one built file.

## How to use this skill

1. Building: follow `frontend-design` for the process (plan, check the plan for generic defaults, build, critique), and take every visual and structural decision from the files below. Where `frontend-design` and this skill disagree, this skill wins: capitals on labels and a bright border on a panel are the chosen look here.
2. Reviewing: apply the `web-design-guidelines` checklist, then check the change against this skill.
3. Finish a view with the passes in [references/passes.md](references/passes.md), in order.

Read only the file that matches the change:

| Change | Read |
| --- | --- |
| Colour, surfaces, status colours, fonts, sizes, density, copy style | [references/tokens-and-type.md](references/tokens-and-type.md) |
| Which ftlui element a part of the page uses, buttons, forms, dialogs, empty and error states, decision cards, state display, the units meter | [references/components.md](references/components.md) |
| The Overview, Conversation, Activity and Documents tabs, milestones, unread markers, workgroup events | [references/conversation-and-activity.md](references/conversation-and-activity.md) |
| Quieter, distill and polish passes on a finished view | [references/passes.md](references/passes.md) |
| The ftlui build and how to refresh it, the chosen fonts, files and hashes | [references/records.md](references/records.md) |

## Rules that always apply

- Reach for an ftlui element before writing one. The page draws no button, panel, dialog, badge or text field of its own. When ftlui lacks what the page needs, add it to ftlui and copy the new build in; do not edit the copied file.
- A rule in `style.css` never holds a literal colour. It names an ftlui token (`--ftl-*`) or a token from the `:root` block at the top of `style.css`.
- Chrome is pixel type, prose is the sans. Never set a message, a brief or markdown in a pixel face, and never set a heading or a button in the sans.
- Colour means state, the same way everywhere: green is merged or ready, ion blue is in progress, red is stuck or destructive, yellow is waiting, amber is what needs the owner and what is selected or focused. State never rides on colour alone: pair it with a word.
- Units are shown as the units meter.
- Every interactive element has a visible `:focus-visible` state, and motion honours `prefers-reduced-motion`.
- The content security policy stays `style-src 'self'` and `font-src 'self'`: no inline style, no font from another host.
- Keep every existing test hook (ids, `data-field`, `data-kind`, `data-option`, `data-decision`, `data-workstream`) under its original name when markup changes.

## What a check enforces

The `web-lint` check reads `app.js`, `style.css` and `index.html` with the ast-grep rules in `internal/web/lint/rules` and fails on what a file alone can show: a literal colour outside `:root`, `transition: all`, a removed focus outline, a gradient, a browser dialog, text given to an HTML parser, a link that goes nowhere, a native button, a field without a name, joined meta strings, three typed dots, and comments. Each rule has examples in `internal/web/lint/tests`. When a correction to the page comes up twice and a file can show it, add a rule with its examples. What the page does, and how it looks, no rule can check.

## Banned defaults

These are tells of generated pages. Do not use them in `internal/web`:

1. Meta strings joined with ` · `. Lay the metadata out instead.
2. A panel around everything. A panel is a hull plate with a heading: a workstream, a decision, a form, the sidebar. A list inside a panel is a list.
3. Glow, blink or pulse as decoration. `pulse` and `blink` mean something is waiting on a person right now.
4. Gradient washes.
5. `transition: all`.
6. A second accent. Amber is the only one.

Also avoid the other templated chrome the `frontend-design` skill lists: an eyebrow above every heading, accenting a single word in a heading, a trailing arrow on every link, a spaced em dash in labels and decorative numbering for content that is not a sequence. The numbers on decision options are real: the number key picks the option.
