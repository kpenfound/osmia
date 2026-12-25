import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import path from "node:path";
import { test } from "node:test";

const modules = process.env.PREVIEW_MODULES || "/tmp/osmia-preview";
const { chromium } = createRequire(path.join(modules, "index.js"))("playwright");
const fixture = await readFile(new URL("projects-board.json", import.meta.url), "utf8");
const board = JSON.parse(fixture);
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

async function body(request) {
  const chunks = [];
  for await (const chunk of request) chunks.push(chunk);
  return JSON.parse(Buffer.concat(chunks));
}

async function serveAsset(request, response) {
  const asset = request.method === "GET" && assets[request.url.split("?")[0]];
  if (!asset) return response.writeHead(404).end();
  const [file, type] = asset;
  const content = await readFile(new URL(`../${file}`, import.meta.url));
  response.writeHead(200, { "Content-Type": type }).end(content);
}

test("Register and edit projects, then confirm or cancel design deletion", { timeout: 30000 }, async () => {
  const requests = [];
  const streams = new Set();
  const refused = { arrived: Promise.withResolvers(), respond: Promise.withResolvers() };
  const retry = { arrived: Promise.withResolvers(), respond: Promise.withResolvers() };
  const server = createServer(async (request, response) => {
    const route = `${request.method} ${request.url}`;
    if (route === "GET /v1/design/s_open/conversation") return json(response, 200, { messages: [] });
    if (route.startsWith("GET /v1/documents/")) return json(response, 200, { revision: 1, content: "Resume uploads." });
    if (route === "POST /v1/transition") {
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      const body = JSON.parse(Buffer.concat(chunks));
      requests.push(body);
      board.subjects = board.subjects.filter((s) => s.id !== body.subject);
      board.queue = board.queue.filter((q) => q.id !== body.subject);
      return json(response, 200, {});
    }
    if (route === "GET /v1/board") return json(response, 200, board);
    if (route === "GET /v1/clients") return json(response, 200, { clients: [] });
    if (route === "GET /v1/health") return json(response, 200, { components: { ci: "off" } });
    if (route === "GET /v1/events") {
      response.writeHead(200, { "Content-Type": "text/event-stream" }).flushHeaders();
      streams.add(response);
      response.on("close", () => streams.delete(response));
      return;
    }
    if (route === "PATCH /v1/projects/p_widgets") {
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      const item = board.subjects.find((s) => s.id === "p_widgets");
      Object.assign(item.data, JSON.parse(Buffer.concat(chunks)));
      return json(response, 200, item);
    }
    if (route === "POST /v1/projects") {
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      const body = JSON.parse(Buffer.concat(chunks));
      requests.push(body);
      if (requests.length === 3) {
        refused.arrived.resolve();
        await refused.respond.promise;
        return json(response, 400, { error: { message: "upstream must be an owner/repository name" } });
      }
      if (requests.length === 4) {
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
    return serveAsset(request, response);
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
    const ci = page.getByRole("combobox", { name: "CI on push" });
    const name = page.getByRole("textbox", { name: "Name", exact: true });
    const upstream = page.getByRole("textbox", { name: "Upstream repository" });
    const fork = page.getByRole("textbox", { name: "Fork, when you deliver through one" });
    const base = page.getByRole("textbox", { name: "Base branch" });
    const register = page.getByRole("button", { name: "Register project", exact: true });
    const error = page.getByRole("alert").filter({ hasText: "upstream must be an owner/repository name" });
    const registered = (name) => page.locator("ftl-panel").filter({ has: page.getByRole("heading", { name, exact: true }) });
    const values = async () => Promise.all([name, upstream, fork, base, ci].map((field) => field.inputValue()));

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
      assert.deepEqual(await values(), ["", "", "", "", "none"]);
    }

    async function checkPanel(project, expectedCI) {
      const panel = registered(project);
      const setting = (label) => panel.getByText(label, { exact: true }).locator("..").locator("span").last();
      assert.equal(await setting("CI on push").textContent(), expectedCI);
    }

    const events = page.waitForResponse(`${origin}/v1/events`);
    await page.goto(`${origin}/#view=projects`);
    await online.waitFor();
    await events;
    assert.deepEqual(await values(), ["", "", "", "", "none"]);
    await name.fill("  Defaults  ");
    await upstream.fill("  example/defaults  ");
    await base.fill("  ");
    await submit("Defaults");

    await name.fill("Cloud");
    await upstream.fill("example/cloud");
    await base.focus();
    await page.keyboard.press("Tab");
    assert.equal(await ci.evaluate((control) => control.matches(":focus-visible") && getComputedStyle(control).outlineStyle === "solid"), true);
    await page.keyboard.press("ArrowDown");
    assert.equal(await ci.inputValue(), "dagger-cloud");
    await submit("Cloud");

    await name.fill("  Forked  ");
    await upstream.fill("  widgets  ");
    await fork.fill("  example-fork/forked  ");
    await base.fill("  release  ");
    await ci.selectOption("dagger-cloud");
    assert.equal(await ci.inputValue(), "dagger-cloud");
    await startRegistration();
    const pending = page.getByRole("button", { name: "Registering…" });
    await refused.arrived.promise;
    await pending.waitFor();
    assert.equal(await pending.isDisabled(), true);
    await pending.click({ force: true });
    refused.respond.resolve();
    await error.waitFor();
    assert.equal(requests.length, 3);
    assert.deepEqual(await values(), ["  Forked  ", "  widgets  ", "  example-fork/forked  ", "  release  ", "dagger-cloud"]);
    await upstream.fill("  example/forked  ");
    await startRegistration();
    await retry.arrived.promise;
    assert.equal(await error.isVisible(), false);
    retry.respond.resolve();
    await registered("Forked").waitFor();
    await register.waitFor();
    assert.deepEqual(await values(), ["", "", "", "", "none"]);

    await page.setViewportSize({ width: 400, height: 800 });
    await name.fill("Next");
    await upstream.fill("example/next");
    await submit("Next");

    for (const request of requests) {
      assert.deepEqual(request.builder_hosts, []);
      assert.deepEqual(request.telemetry_services, []);
      assert.equal(request.delivery, "");
    }
    assert.deepEqual(requests.map(({name, upstream, fork, base_branch, ci}) => ({name, upstream, fork, base_branch, ci})), [
      { name: "Defaults", upstream: "example/defaults", fork: "", base_branch: "main", ci: "none" },
      { name: "Cloud", upstream: "example/cloud", fork: "", base_branch: "main", ci: "dagger-cloud" },
      { name: "Forked", upstream: "widgets", fork: "example-fork/forked", base_branch: "release", ci: "dagger-cloud" },
      { name: "Forked", upstream: "example/forked", fork: "example-fork/forked", base_branch: "release", ci: "dagger-cloud" },
      { name: "Next", upstream: "example/next", fork: "", base_branch: "main", ci: "none" },
    ]);
    await page.reload();
    await online.waitFor();
    await checkPanel("Defaults", "none (no wait for CI)");
    await checkPanel("Cloud", "dagger-cloud");
    await checkPanel("Forked", "dagger-cloud");
    await checkPanel("Next", "none (no wait for CI)");
    assert.equal(await registered("Forked").getByText("example-fork/forked", { exact: true }).count(), 1);
    assert.equal(await registered("Forked").getByText("release", { exact: true }).count(), 1);
    assert.deepEqual(await values(), ["", "", "", "", "none"]);

    const widgets = registered("Widgets");
    const edit = page.getByRole("button", { name: "Edit Widgets" });
    await edit.click();
    await widgets.getByRole("textbox", { name: "Base branch" }).fill("discard");
    await page.getByRole("button", { name: "Cancel editing Widgets" }).click();
    await edit.click();
    assert.equal(await widgets.getByRole("textbox", { name: "Base branch" }).inputValue(), "release");
    await widgets.getByRole("textbox", { name: "Fork, when you deliver through one" }).fill("");
    await widgets.getByRole("combobox", { name: "Delivery" }).selectOption("jev");
    await widgets.getByRole("checkbox", { name: /Mac.belt/ }).click();
    await widgets.getByRole("textbox", { name: /Telemetry services/ }).fill("api\njobs");
    await page.getByRole("button", { name: "Save Widgets" }).click();
    await edit.waitFor();
    await page.reload();
    await online.waitFor();
    await widgets.getByText("api, jobs", { exact: true }).waitFor();
    await widgets.getByText(/Jev may land/).waitFor();
    await widgets.getByText(/Mac.belt/).waitFor();
    await edit.click();
    const native = widgets.getByRole("checkbox", { name: /Mac.belt/ });
    assert.equal(await native.isChecked(), true);
    const replacement = { ...board.builder_hosts["Mac.belt"], builder_id: "9fadbca12345789a" };
    board.builder_hosts["Mac.belt"] = replacement;
    for (const stream of streams) stream.write("event: board\ndata: {}\n\n");
    await widgets.getByText("9fadbca12345").waitFor();
    assert.equal(await native.isChecked(), false);
    assert.equal(await widgets.getByRole("textbox", { name: /Telemetry services/ }).inputValue(), "api\njobs");
    await page.getByRole("button", { name: "Cancel editing Widgets" }).click();
    for (const [width, height] of [[1300, 900], [400, 800]]) {
      await page.setViewportSize({ width, height });
      await register.scrollIntoViewIfNeeded();
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth === innerWidth &&
        document.querySelector("main").scrollWidth === document.querySelector("main").clientWidth), true);
    }
    board.subjects.push({ id: "s_open", kind: "design", state: "open", name: "Resume uploads", data: {} });
    board.queue = [{ id: "s_wait", title: "Retry uploads", projects: ["p_widgets"], position: 1, status: "proposed" }];
    for (const [view, subject, from, label, confirm] of [
      ["design", "s_open", "open", "Delete design session", "Delete session"],
      ["queue", "s_wait", "proposed", "Delete queued item", "Delete item"],
    ]) {
      await page.goto(origin + "/?fixture=" + subject + "#view=" + view + "&id=" + subject);
      const remove = page.getByRole("button", { name: label });
      const count = requests.length;
      await remove.click();
      await page.getByRole("button", { name: "Cancel", exact: true }).click();
      assert.equal(requests.length, count);
      await remove.click();
      const sent = page.waitForResponse(origin + "/v1/transition");
      await page.getByRole("button", { name: confirm, exact: true }).click();
      await sent;
      assert.deepEqual(requests.at(-1), { subject, from, to: "gone" });
    }
  } finally {
    refused.respond.resolve();
    retry.respond.resolve();
    await browser?.close();
    server.close();
    server.closeAllConnections();
  }
});

test("Register and edit GitLab projects beside GitHub ones", { timeout: 30000 }, async () => {
  const board = JSON.parse(fixture);
  board.subjects.push({ id: "p_tools", kind: "project", state: "active", name: "Tools", data: { host: "gitlab", upstream: "group/subgroup/tools", base_branch: "main", ci: "dagger-cloud" } });
  const requests = [];
  let delivery = "github, gitlab";
  let refusal = "";
  const server = createServer(async (request, response) => {
    const route = `${request.method} ${request.url}`;
    if (route === "GET /v1/board") return json(response, 200, board);
    if (route === "GET /v1/clients") return json(response, 200, { clients: [] });
    if (route === "GET /v1/health") return delivery ? json(response, 200, { components: { delivery } }) : json(response, 500, { error: { message: "the service cannot answer" } });
    if (route === "GET /v1/events") return response.writeHead(200, { "Content-Type": "text/event-stream" }).flushHeaders();
    if (route === "PATCH /v1/projects/p_tools") {
      const settings = await body(request);
      requests.push(settings);
      const item = board.subjects.find((s) => s.id === "p_tools");
      Object.assign(item.data, settings);
      return json(response, 200, item);
    }
    if (route === "POST /v1/projects") {
      const { name, ...data } = await body(request);
      requests.push({ name, ...data });
      if (refusal) return json(response, 409, { error: { message: refusal } });
      const project = { id: `p_${name.toLowerCase()}`, kind: "project", state: "active", name, data };
      board.subjects.push(project);
      return json(response, 201, project);
    }
    return serveAsset(request, response);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  let browser;
  try {
    browser = await chromium.launch();
    const page = await browser.newPage({ viewport: { width: 1300, height: 900 } });
    page.setDefaultTimeout(5000);
    const problems = [];
    page.on("pageerror", (e) => problems.push(String(e)));
    const panel = (name) => page.locator("ftl-panel").filter({ has: page.getByRole("heading", { name, exact: true }) });
    const form = panel("Register a project");
    const host = form.getByRole("combobox", { name: "Repository host" });
    const ci = form.getByRole("combobox", { name: "CI on push" });
    const name = form.getByRole("textbox", { name: "Name", exact: true });
    const upstream = form.getByRole("textbox", { name: /^Upstream/ });
    const fork = form.getByRole("textbox", { name: /^Fork/ });
    const state = form.getByRole("status");
    const register = form.getByRole("button", { name: "Register project", exact: true });
    const options = (select) => select.locator("option").allTextContents();
    const values = () => Promise.all([host, name, upstream, fork, ci].map((control) => control.inputValue()));
    const words = () => form.evaluate((node) => [node.textContent, ...[...node.querySelectorAll("ftl-input")].flatMap((input) => [input.label, input.placeholder, input.hint])].join("\n"));
    const fits = async () => {
      for (const [width, height] of [[1300, 900], [400, 800]]) {
        await page.setViewportSize({ width, height });
        await host.scrollIntoViewIfNeeded();
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth === innerWidth &&
          document.querySelector("main").scrollWidth === document.querySelector("main").clientWidth), true);
      }
      await page.setViewportSize({ width: 1300, height: 900 });
    };
    const submit = async () => {
      const answered = page.waitForResponse((response) => response.request().method() === "POST" && response.url().endsWith("/v1/projects"));
      await register.click();
      await answered;
      await register.waitFor();
    };
    const defaults = ["github", "", "", "", "none"];
    const githubWords = /owner\/repo[\s\S]*you\/repo/;

    await page.goto(`http://127.0.0.1:${server.address().port}/#view=projects`);
    await page.locator('body[data-connection="live"]').waitFor();
    assert.deepEqual(await options(host), ["GitHub", "GitLab"]);
    assert.deepEqual(await values(), defaults);
    assert.deepEqual(await options(ci), ["none", "dagger-cloud"]);
    assert.match(await words(), githubWords);
    await fits();

    await ci.selectOption("dagger-cloud");
    await name.focus();
    await page.keyboard.press("Tab");
    assert.equal(await host.evaluate((control) => control.matches(":focus-visible") && getComputedStyle(control).outlineStyle === "solid"), true);
    const read = page.waitForResponse((response) => response.url().endsWith("/v1/health"));
    await page.keyboard.press("ArrowDown");
    await read;
    assert.equal(await host.inputValue(), "gitlab");
    assert.equal(await ci.inputValue(), "none");
    assert.deepEqual(await options(ci), ["none", "gitlab-ci"]);
    const gitlabWords = await words();
    assert.doesNotMatch(gitlabWords, /owner|\brepo\b|Dagger Cloud|GITLAB_TOKEN/);
    assert.match(gitlabWords, /namespace\/project path, with every nested group/);
    await fits();

    await name.fill("Nested");
    await upstream.fill("  group/subgroup/widgets  ");
    await fork.fill("me/forks/widgets");
    await ci.selectOption("gitlab-ci");
    refusal = "project Nested is already registered as p_other";
    await submit();
    await form.getByRole("alert").filter({ hasText: refusal }).waitFor();
    assert.deepEqual(await values(), ["gitlab", "Nested", "  group/subgroup/widgets  ", "me/forks/widgets", "gitlab-ci"]);
    refusal = "";
    await submit();
    await panel("Nested").getByText("group/subgroup/widgets", { exact: true }).waitFor();
    assert.equal(await panel("Nested").getByText("GitLab", { exact: true }).count(), 1);
    assert.deepEqual(requests.at(-1), { name: "Nested", host: "gitlab", upstream: "group/subgroup/widgets", fork: "me/forks/widgets", base_branch: "main", ci: "gitlab-ci", delivery: "", builder_hosts: [], telemetry_services: [] });
    assert.deepEqual(await values(), defaults);
    assert.deepEqual(await options(ci), ["none", "dagger-cloud"]);
    assert.match(await words(), githubWords);

    delivery = "github";
    await host.selectOption("gitlab");
    await state.getByText("GitLab needs GITLAB_TOKEN. Set it for the service, then restart the service.").waitFor();
    await fits();
    await name.fill("Early");
    await upstream.fill("group/early");
    refusal = "host is github";
    await submit();
    await form.getByRole("alert").filter({ hasText: refusal }).waitFor();
    assert.deepEqual(await values(), ["gitlab", "Early", "group/early", "", "none"]);
    assert.match(await state.textContent(), /GITLAB_TOKEN/);
    await host.selectOption("github");
    assert.equal(await state.textContent(), "");
    assert.equal(await upstream.inputValue(), "group/early");

    delivery = "";
    await host.selectOption("gitlab");
    await state.getByText(/could not read whether it is, but you can still try/).waitFor();
    await fits();
    refusal = "";
    await submit();
    await panel("Early").getByText("group/early", { exact: true }).waitFor();
    assert.equal(requests.at(-1).host, "gitlab");

    delivery = "github";
    const tools = panel("Tools");
    const editTools = page.getByRole("button", { name: "Edit Tools" });
    const stored = tools.getByRole("combobox", { name: "CI on push" });
    await editTools.click();
    await tools.getByRole("status").getByText(/GitLab needs GITLAB_TOKEN/).waitFor();
    await page.getByRole("button", { name: "Cancel editing Tools" }).click();
    delivery = "github, gitlab";
    await editTools.click();
    assert.equal(await tools.getByRole("combobox", { name: "Repository host" }).count(), 0);
    assert.deepEqual(await options(stored), ["none", "gitlab-ci", "dagger-cloud"]);
    assert.equal(await stored.inputValue(), "dagger-cloud");
    assert.equal(await tools.getByRole("textbox", { name: /^Fork project path/ }).getAttribute("placeholder"), "you/project…");
    await fits();
    await page.getByRole("button", { name: "Save Tools" }).click();
    await editTools.waitFor();
    assert.equal(requests.at(-1).ci, "dagger-cloud");
    assert.equal("host" in requests.at(-1), false);
    await editTools.click();
    await stored.selectOption("gitlab-ci");
    await page.getByRole("button", { name: "Save Tools" }).click();
    await tools.getByText("gitlab-ci", { exact: true }).waitFor();
    assert.equal(requests.at(-1).ci, "gitlab-ci");
    await page.getByRole("button", { name: "Edit Widgets" }).click();
    assert.deepEqual(await options(panel("Widgets").getByRole("combobox", { name: "CI on push" })), ["none", "dagger-cloud"]);
    assert.deepEqual(problems, []);
  } finally {
    await browser?.close();
    server.close();
    server.closeAllConnections();
  }
});
