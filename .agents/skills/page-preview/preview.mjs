import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";

const args = Object.fromEntries(process.argv.slice(2).map((a) => a.replace(/^--/, "").split(/=(.*)/s).slice(0, 2)));
if (!args.out) {
  console.error("usage: node preview.mjs --out=<file.png> [--hash='#view=home'] [--width=1300] [--height=900] [--api=<url>] [--board=<file.json>] [--clients=<file.json>] [--health=<file.json>] [--click=<selector>] [--scroll=top|<pixels>] [--clip=x,y,w,h] [--scale=1] [--storage=key=value]");
  process.exit(2);
}
const web = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../internal/web");
const modules = process.env.PREVIEW_MODULES || "/tmp/osmia-preview";
const { chromium } = createRequire(path.join(modules, "index.js"))("playwright");
const api = (args.api || "").replace(/\/$/, "");
const fixtures = { "/v1/board": args.board, "/v1/clients": args.clients, "/v1/health": args.health };
const assets = {
  "/": ["index.html", "text/html; charset=utf-8"],
  "/app.js": ["app.js", "text/javascript"],
  "/style.css": ["style.css", "text/css"],
  "/favicon.svg": ["favicon.svg", "image/svg+xml"],
  "/ftlui.js": ["ftlui/ftlui.js", "text/javascript"],
  "/ftlui-tokens.css": ["ftlui/tokens.css", "text/css"],
  "/fonts/Jersey10-Regular.woff2": ["fonts/jersey-10/Jersey10-Regular.woff2", "font/woff2"],
  "/fonts/PixelifySans-Variable.woff2": ["fonts/pixelify-sans/PixelifySans-Variable.woff2", "font/woff2"],
  "/fonts/InstrumentSans-Variable.woff2": ["fonts/instrument-sans/InstrumentSans-Variable.woff2", "font/woff2"],
  "/fonts/JetBrainsMono-Variable.woff2": ["fonts/jetbrains-mono/JetBrainsMono-Variable.woff2", "font/woff2"],
};

const server = http.createServer(async (req, res) => {
  const url = new URL(req.url, "http://preview");
  const asset = assets[url.pathname];
  if (asset) {
    res.writeHead(200, { "content-type": asset[1] });
    return res.end(fs.readFileSync(path.join(web, asset[0])));
  }
  if (url.pathname === "/v1/events") {
    res.writeHead(200, { "content-type": "text/event-stream" });
    return res.write("event: board\ndata: {}\n\n");
  }
  if (req.method !== "GET") {
    res.writeHead(405, { "content-type": "application/json" });
    return res.end(JSON.stringify({ error: { code: "refused", message: "The preview only reads." } }));
  }
  if (fixtures[url.pathname]) {
    res.writeHead(200, { "content-type": "application/json" });
    return res.end(fs.readFileSync(fixtures[url.pathname]));
  }
  if (!api) {
    res.writeHead(200, { "content-type": "application/json" });
    return res.end(url.pathname === "/v1/board" ? JSON.stringify({ as_of: new Date().toISOString(), paused: false, subjects: [], decisions: [], turns: [], operations: [] }) : "{}");
  }
  try {
    const upstream = await fetch(api + url.pathname + url.search);
    res.writeHead(upstream.status, { "content-type": upstream.headers.get("content-type") || "application/json" });
    res.end(Buffer.from(await upstream.arrayBuffer()));
  } catch (e) {
    res.writeHead(502);
    res.end(String(e));
  }
});
await new Promise((done) => server.listen(0, "127.0.0.1", done));
const origin = `http://127.0.0.1:${server.address().port}`;

const browser = await chromium.launch();
const page = await browser.newPage({ viewport: { width: Number(args.width || 1300), height: Number(args.height || 900) }, deviceScaleFactor: Number(args.scale || 1) });
page.on("pageerror", (e) => console.log("page error:", String(e).slice(0, 400)));
page.on("console", (m) => m.type() === "error" && console.log("console error:", m.text().slice(0, 400)));
if (args.storage) {
  await page.goto(origin + "/");
  const [key, value] = args.storage.split(/=(.*)/s);
  await page.evaluate(([k, v]) => localStorage.setItem(k, v), [key, value]);
}
await page.goto(origin + "/" + (args.hash || ""));
await page.waitForTimeout(Number(args.wait || 3000));
if (args.click) {
  await page.click(args.click);
  await page.waitForTimeout(400);
}
if (args.scroll) {
  await page.evaluate((to) => (document.querySelector("main").scrollTop = to === "top" ? 0 : Number(to)), args.scroll);
  await page.waitForTimeout(400);
}
console.log(await page.evaluate(() => JSON.stringify({ documentWidth: document.documentElement.scrollWidth, viewportWidth: innerWidth, mainScrollTop: document.querySelector("main").scrollTop, mainScrollHeight: document.querySelector("main").scrollHeight })));
const clip = args.clip && args.clip.split(",").map(Number);
await page.screenshot({ path: args.out, ...(clip ? { clip: { x: clip[0], y: clip[1], width: clip[2], height: clip[3] } } : {}) });
await browser.close();
server.close();
server.closeAllConnections();
