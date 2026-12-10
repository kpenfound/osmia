---
name: page-preview
description: Renders Osmia's web page in a headless browser and saves a screenshot, so a change under internal/web can be looked at before it is reported as done. Use when building, changing or reviewing anything in internal/web, when a layout, overflow or pinned element has to be checked at a given width, and when asked what the page looks like.
---

# Page preview

`preview.mjs` beside this file serves `internal/web` as the service does, opens it in headless Chromium and writes a PNG. Read the PNG with the image-reading tool and look at it. A change to the page that nobody looked at is not finished: the script exists because CSS and layout cannot be judged from the source.

The page itself has no Node dependency and gains none from this. The script is a development tool and nothing in `internal/web` refers to it.

## Set up once per machine

```sh
npm install --prefix /tmp/osmia-preview playwright
(cd /tmp/osmia-preview && npx playwright install chromium-headless-shell)
```

The script loads Playwright from `/tmp/osmia-preview`, or from the directory `PREVIEW_MODULES` names. A system Firefox or Chrome will not do: Playwright drives its own build.

## Take a screenshot

```sh
node .agents/skills/page-preview/preview.mjs --out=/tmp/page.png --hash='#view=home'
```

| Option | Meaning |
| --- | --- |
| `--out` | The PNG to write. Required. |
| `--hash` | The view, as the page's URL fragment. Read `route()` and `link()` in `app.js` for the keys: `view`, `id`, `tab`, `unit`, `entry`. |
| `--width`, `--height` | The viewport. Take a wide one (1300 by 900) and a phone (400 by 800) for any layout change. |
| `--api` | A running service to read, such as the owner's factory. Only `GET` requests are passed on, so the preview cannot answer a decision, send a message or pause anything. |
| `--board`, `--clients`, `--health` | A JSON file served as `/v1/board`, `/v1/clients` or `/v1/health` in place of the service's. Use one to show a state the running service is not in: many sessions, a stuck unit, an empty factory. |
| `--click` | A selector to click before the screenshot, to open a panel or a fold. |
| `--scroll` | `top`, or a pixel offset of the page's scrolling `main`. |
| `--storage` | `key=value` for `localStorage`, such as `overview=shown`. |
| `--clip` | `x,y,width,height` to capture one region. With `--scale=3` it shows a seam or a one-pixel gap. |

Without `--api` or `--board` the page shows an empty factory.

The script prints the document's width beside the viewport's, and the scroll position of `main`. A document wider than its viewport is a horizontal overflow: fix it before looking at anything else.

## What to check

- The change at rest and after scrolling. A pinned element only shows its faults once the content has moved under it.
- A wide viewport and a phone.
- The state the change is about, and the empty state. Build a board file for a state the running service is not in: save `GET /v1/board`, edit it, and pass it with `--board`.
- The console lines the script prints. A page error means the screenshot shows a broken page.

Report which views and widths you looked at. Say so when a state could not be shown.
