import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import path from "node:path";
import { test } from "node:test";

const modules = process.env.PREVIEW_MODULES || "/tmp/osmia-preview";
const { chromium } = createRequire(path.join(modules, "index.js"))("playwright");
const board = JSON.parse(await readFile(new URL("projects-board.json", import.meta.url), "utf8"));
const assets = {
  "/": ["index.html", "text/html"],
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

function json(response, status, data) {
  response.writeHead(status, { "Content-Type": "application/json" }).end(JSON.stringify(data));
}

test("Projects registers independent choices and keeps failed entries for retry", { timeout: 30000 }, async () => {
  const requests = [];
  const streams = new Set();
  const refused = { arrived: Promise.withResolvers(), respond: Promise.withResolvers() };
  const retry = { arrived: Promise.withResolvers(), respond: Promise.withResolvers() };
  const server = createServer(async (request, response) => {
    const route = `${request.method} ${request.url}`;
    if (route === "GET /v1/board") return json(response, 200, board);
    if (route === "GET /v1/clients") return json(response, 200, { clients: [] });
    if (route === "GET /v1/health") return json(response, 200, { components: { checks: "agent", ci: "off" } });
    if (route === "GET /v1/events") {
      response.writeHead(200, { "Content-Type": "text/event-stream" }).flushHeaders();
      streams.add(response);
      response.on("close", () => streams.delete(response));
      return;
    }
    if (route === "POST /v1/projects") {
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      const body = JSON.parse(Buffer.concat(chunks));
      requests.push(body);
      if (requests.length === 4) {
        refused.arrived.resolve();
        await refused.respond.promise;
        return json(response, 400, { error: { message: "upstream must be an owner/repository name" } });
      }
      if (requests.length === 5) {
        retry.arrived.resolve();
        await retry.respond.promise;
      }
      const { name, ...data } = body;
      const project = { id: `p_${name.toLowerCase()}`, kind: "project", state: "active", name, data };
      board.subjects.push(project);
      json(response, 201, project);
      for (const stream of streams) stream.write("event: board\ndata: {}\n\n");
      return;
    }
    const asset = request.method === "GET" && assets[request.url];
    if (!asset) return response.writeHead(404).end();
    const [file, type] = asset;
    const content = await readFile(new URL(`../${file}`, import.meta.url));
    response.writeHead(200, { "Content-Type": type }).end(content);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  let browser;
  try {
    browser = await chromium.launch();
    const page = await browser.newPage({ viewport: { width: 1300, height: 900 } });
    page.setDefaultTimeout(5000);
    const origin = `http://127.0.0.1:${server.address().port}`;
    await page.route("**/*", (route) => route.request().url().startsWith(origin + "/") ? route.continue() : route.abort());
    const online = page.locator('body[data-connection="live"]');
    const checks = page.getByRole("combobox", { name: "Hill Climb checks" });
    const ci = page.getByRole("combobox", { name: "CI on push" });
    const name = page.getByRole("textbox", { name: "Name", exact: true });
    const upstream = page.getByRole("textbox", { name: "Upstream repository" });
    const fork = page.getByRole("textbox", { name: "Fork, when you deliver through one" });
    const base = page.getByRole("textbox", { name: "Base branch" });
    const register = page.getByRole("button", { name: "Register project", exact: true });
    const error = page.getByRole("alert").filter({ hasText: "upstream must be an owner/repository name" });
    const registered = (name) => page.locator("ftl-panel").filter({ has: page.getByRole("heading", { name, exact: true }) });
    const values = async () => Promise.all([name, upstream, fork, base, checks, ci].map((field) => field.inputValue()));

    async function startRegistration() {
      const request = page.waitForRequest((request) => request.method() === "POST" && request.url() === `${origin}/v1/projects`);
      await register.click();
      await request;
    }

    async function submit(project) {
      const count = requests.length;
      await startRegistration();
      await registered(project).waitFor();
      await register.waitFor();
      assert.equal(requests.length, count + 1);
      assert.deepEqual(await values(), ["", "", "", "", "agent", "none"]);
    }

    async function checkPanel(project, expectedChecks, expectedCI) {
      const panel = registered(project);
      const setting = (label) => panel.getByText(label, { exact: true }).locator("..").locator("span").last();
      assert.equal(await setting("Hill Climb checks").textContent(), expectedChecks);
      assert.equal(await setting("CI on push").textContent(), expectedCI);
    }

    const events = page.waitForResponse(`${origin}/v1/events`);
    await page.goto(`${origin}/#view=projects`);
    await online.waitFor();
    await events;
    assert.deepEqual(await values(), ["", "", "", "", "agent", "none"]);
    await name.fill("  Defaults  ");
    await upstream.fill("  example/defaults  ");
    await base.fill("  ");
    await submit("Defaults");

    await name.fill("Cloud");
    await upstream.fill("example/cloud");
    await base.focus();
    for (const choice of [checks, ci]) {
      await page.keyboard.press("Tab");
      assert.equal(await choice.evaluate((control) => control.matches(":focus-visible") && getComputedStyle(control).outlineStyle === "solid"), true);
      await page.keyboard.press("ArrowDown");
      assert.equal(await choice.inputValue(), choice === checks ? "dagger" : "dagger-cloud");
      if (choice === checks) await page.keyboard.press("ArrowUp");
    }
    assert.equal(await checks.inputValue(), "agent");
    await submit("Cloud");

    await name.fill("Runner");
    await upstream.fill("example/runner");
    await checks.selectOption("dagger");
    assert.equal(await ci.inputValue(), "none");
    await submit("Runner");

    await name.fill("  Both  ");
    await upstream.fill("  widgets  ");
    await fork.fill("  example-fork/both  ");
    await base.fill("  release  ");
    await ci.selectOption("dagger-cloud");
    await checks.selectOption("dagger");
    assert.equal(await ci.inputValue(), "dagger-cloud");
    await startRegistration();
    const pending = page.getByRole("button", { name: "Registering…" });
    await refused.arrived.promise;
    await pending.waitFor();
    assert.equal(await pending.isDisabled(), true);
    await pending.click({ force: true });
    refused.respond.resolve();
    await error.waitFor();
    assert.equal(requests.length, 4);
    assert.deepEqual(await values(), ["  Both  ", "  widgets  ", "  example-fork/both  ", "  release  ", "dagger", "dagger-cloud"]);
    await upstream.fill("  example/both  ");
    await startRegistration();
    await retry.arrived.promise;
    assert.equal(await error.isVisible(), false);
    retry.respond.resolve();
    await registered("Both").waitFor();
    await register.waitFor();
    assert.deepEqual(await values(), ["", "", "", "", "agent", "none"]);

    await page.setViewportSize({ width: 400, height: 800 });
    await name.fill("Next");
    await upstream.fill("example/next");
    await submit("Next");

    assert.deepEqual(requests, [
      { name: "Defaults", upstream: "example/defaults", fork: "", base_branch: "main", checks: "agent", ci: "none" },
      { name: "Cloud", upstream: "example/cloud", fork: "", base_branch: "main", checks: "agent", ci: "dagger-cloud" },
      { name: "Runner", upstream: "example/runner", fork: "", base_branch: "main", checks: "dagger", ci: "none" },
      { name: "Both", upstream: "widgets", fork: "example-fork/both", base_branch: "release", checks: "dagger", ci: "dagger-cloud" },
      { name: "Both", upstream: "example/both", fork: "example-fork/both", base_branch: "release", checks: "dagger", ci: "dagger-cloud" },
      { name: "Next", upstream: "example/next", fork: "", base_branch: "main", checks: "agent", ci: "none" },
    ]);
    await page.reload();
    await online.waitFor();
    await checkPanel("Defaults", "agent (no service runner)", "none (no wait for CI)");
    await checkPanel("Cloud", "agent (no service runner)", "dagger-cloud");
    await checkPanel("Runner", "dagger", "none (no wait for CI)");
    await checkPanel("Both", "dagger", "dagger-cloud");
    await checkPanel("Next", "agent (no service runner)", "none (no wait for CI)");
    assert.equal(await registered("Both").getByText("example-fork/both", { exact: true }).count(), 1);
    assert.equal(await registered("Both").getByText("release", { exact: true }).count(), 1);
    assert.deepEqual(await values(), ["", "", "", "", "agent", "none"]);

    for (const [width, height] of [[1300, 900], [400, 800]]) {
      await page.setViewportSize({ width, height });
      await register.scrollIntoViewIfNeeded();
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth === innerWidth &&
        document.querySelector("main").scrollWidth === document.querySelector("main").clientWidth), true);
    }
  } finally {
    refused.respond.resolve();
    retry.respond.resolve();
    await browser?.close();
    server.close();
    server.closeAllConnections();
  }
});
