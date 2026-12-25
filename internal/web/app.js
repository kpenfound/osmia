"use strict";

const api = "/v1";
const main = document.getElementById("main");
let board = { as_of: "", subjects: [], decisions: [], turns: [], operations: [], queue: [] };
let fleet = { clients: [], limit: 0 };
let drafts = {};
const known = { states: new Map(), left: new Set(), ready: new Set(), queued: [], subjects: [] };

function el(tag, attrs, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(attrs || {})) {
    if (value === false || value == null) continue;
    if (key === "class") node.className = value;
    else if (key === "text") node.textContent = value;
    else if (key.startsWith("on")) node.addEventListener(key.slice(2), value);
    else node.setAttribute(key, value === true ? "" : value);
  }
  for (const child of children.flat()) {
    if (child != null && child !== false) node.append(child);
  }
  return node;
}

function markdownClosingMark(text, mark, start) {
  let end = text.indexOf(mark, start);
  while (end !== -1 && (text[end - 1] === mark[0] || text[end + mark.length] === mark[0])) {
    end = text.indexOf(mark, end + mark.length);
  }
  return end;
}

function markdownInline(text, depth = 0) {
  const out = document.createDocumentFragment();
  if (depth > 24) {
    out.append(text);
    return out;
  }
  let literal = '';
  const flush = () => { out.append(literal); literal = ''; };
  for (let i = 0; i < text.length;) {
    if (text[i] === '`') {
      const mark = /^`+/.exec(text.slice(i))[0];
      const end = markdownClosingMark(text, mark, i + mark.length);
      if (end > i + mark.length) {
        flush();
        out.append(el('code', {}, text.slice(i + mark.length, end)));
        i = end + mark.length;
        continue;
      }
      literal += mark;
      i += mark.length;
      continue;
    }
    if (text[i] === '[' && text[i - 1] !== '!') {
      const labelEnd = text.indexOf('](', i + 1);
      if (labelEnd !== -1) {
        let end = labelEnd + 2;
        let nesting = 1;
        for (; end < text.length; end++) {
          if (text[end] === '(') nesting++;
          if (text[end] === ')' && --nesting === 0) break;
        }
        if (nesting === 0) {
          const target = text.slice(labelEnd + 2, end);
          flush();
          if (/^(https?:|mailto:)[^\s<>]+$/i.test(target)) {
            out.append(el('a', { href: target, target: '_blank', rel: 'noopener noreferrer' }, markdownInline(text.slice(i + 1, labelEnd), depth + 1)));
          } else {
            out.append(text.slice(i, end + 1));
          }
          i = end + 1;
          continue;
        }
        literal += text.slice(i);
        break;
      }
    }
    if (text[i] === '*' || text[i] === '_') {
      const char = text[i];
      const mark = new RegExp('^' + (char === '*' ? '\\*' : '_') + '+').exec(text.slice(i))[0];
      const end = markdownClosingMark(text, mark, i + mark.length);
      if (mark.length <= 3 && end > i + mark.length && !/\s/.test(text[i + mark.length]) &&
          !/\s/.test(text[end - 1]) && !(char === '_' && /\w/.test(text[i - 1] || ''))) {
        flush();
        const body = markdownInline(text.slice(i + mark.length, end), depth + 1);
        out.append(mark.length === 3 ? el('strong', {}, el('em', {}, body)) :
          el(mark.length === 2 ? 'strong' : 'em', {}, body));
        i = end + mark.length;
        continue;
      }
      literal += mark;
      i += mark.length;
      continue;
    }
    literal += text[i++];
  }
  flush();
  return out;
}

function markdownCells(line) {
  let value = line.trim();
  if (!value.includes('|')) return null;
  if (value.startsWith('|')) value = value.slice(1);
  if (value.endsWith('|') && !value.endsWith('\\|')) value = value.slice(0, -1);
  const cells = [];
  let cell = '';
  let ticks = '';
  for (let i = 0; i < value.length;) {
    if (value[i] === '\\' && value[i + 1] === '|') {
      cell += '|';
      i += 2;
    } else if (value[i] === '`') {
      const mark = /^`+/.exec(value.slice(i))[0];
      if (!ticks) ticks = mark;
      else if (ticks === mark) ticks = '';
      cell += mark;
      i += mark.length;
    } else if (value[i] === '|' && !ticks) {
      cells.push(cell.trim());
      cell = '';
      i++;
    } else {
      cell += value[i++];
    }
  }
  cells.push(cell.trim());
  return cells;
}

function renderMarkdown(text, depth = 0) {
  const out = el('div', { class: 'markdown' });
  const lines = text.split('\n');
  const fence = (line) => /^ {0,3}(`{3,}|~{3,})([^`]*)$/.exec(line);
  const list = (line) => /^( *)([-+*]|\d+[.)]) +(.*)$/.exec(line);
  const heading = (line) => /^ {0,3}(#{1,6}) +(.+)$/.exec(line);
  const quote = (line) => /^ {0,3}> ?(.*)$/.exec(line);
  const table = (i) => {
    const cells = markdownCells(lines[i] || '');
    const rules = markdownCells(lines[i + 1] || '');
    return cells && rules && cells.length === rules.length && rules.every((s) => /^:?-{3,}:?$/.test(s)) ? { cells, rules } : null;
  };
  if (depth > 24) {
    out.append(el('p', {}, text));
    return out;
  }
  for (let i = 0; i < lines.length;) {
    if (!lines[i].trim()) {
      out.append(lines[i]);
      if (i < lines.length - 1) out.append('\n');
      i++;
      continue;
    }
    const f = fence(lines[i]);
    const h = heading(lines[i]);
    const q = quote(lines[i]);
    const item = list(lines[i]);
    const t = table(i);
    if (f) {
      let end = i + 1;
      const closing = new RegExp('^ {0,3}' + f[1][0] + '{' + f[1].length + ',}\\s*$');
      while (end < lines.length && !closing.test(lines[end])) end++;
      if (end === lines.length) {
        out.append(el('p', {}, lines.slice(i).join('\n')));
        break;
      }
      out.append(el('pre', {}, el('code', {}, lines.slice(i + 1, end).join('\n'))));
      i = end + 1;
    } else if (h) {
      out.append(el('h' + h[1].length, {}, markdownInline(h[2])));
      i++;
    } else if (q) {
      const body = [];
      while (i < lines.length && quote(lines[i])) body.push(quote(lines[i++])[1]);
      out.append(el('blockquote', {}, renderMarkdown(body.join('\n'), depth + 1)));
    } else if (item) {
      const indent = item[1].length;
      const ordered = /^\d/.test(item[2]);
      const node = el(ordered ? 'ol' : 'ul', ordered ? { start: parseInt(item[2], 10) } : {});
      while (i < lines.length) {
        const next = list(lines[i]);
        if (!next || next[1].length !== indent || /^\d/.test(next[2]) !== ordered) break;
        const body = [next[3]];
        const contentIndent = next[1].length + next[2].length + 1;
        i++;
        while (i < lines.length) {
          if (!lines[i].trim()) {
            let after = i + 1;
            while (after < lines.length && !lines[after].trim()) after++;
            if (after >= lines.length || lines[after].search(/\S/) <= indent) break;
            body.push(lines[i++]);
          } else if (lines[i].search(/\S/) > indent) {
            body.push(lines[i].slice(Math.min(contentIndent, lines[i].search(/\S/))));
            i++;
          } else break;
        }
        node.append(el('li', {}, renderMarkdown(body.join('\n'), depth + 1)));
      }
      out.append(node);
    } else if (t) {
      let end = i + 2;
      const rows = [];
      let malformed = false;
      while (end < lines.length && lines[end].includes('|') && lines[end].trim()) {
        const cells = markdownCells(lines[end++]);
        if (cells.length !== t.cells.length) malformed = true;
        rows.push(cells);
      }
      if (malformed) {
        out.append(el('p', {}, lines.slice(i, end).join('\n')));
      } else {
        const row = (cells, tag) => el('tr', {}, ...cells.map((cell, column) => {
          const rule = t.rules[column];
          const align = rule.endsWith(':') ? (rule.startsWith(':') ? 'center' : 'right') : 'left';
          return el(tag, { class: 'align-' + align }, markdownInline(cell));
        }));
        out.append(el('div', { class: 'markdown-table', tabindex: '0', role: 'region', 'aria-label': 'Table' },
          el('table', {}, el('thead', {}, row(t.cells, 'th')), el('tbody', {}, ...rows.map((cells) => row(cells, 'td'))))));
      }
      i = end;
    } else {
      const body = [lines[i++]];
      while (i < lines.length && lines[i].trim() && !fence(lines[i]) && !heading(lines[i]) &&
          !quote(lines[i]) && !list(lines[i]) && !table(i)) body.push(lines[i++]);
      out.append(el('p', {}, markdownInline(body.join('\n'))));
    }
    if (i < lines.length) out.append('\n');
  }
  return out;
}

async function call(method, path, body) {
  const response = await fetch(api + path, {
    method,
    headers: body ? { "Content-Type": "application/json" } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  const text = await response.text();
  const data = text && response.headers.get("Content-Type")?.includes("json") ? JSON.parse(text) : text;
  if (!response.ok) throw new Error(data?.error?.message || `The service answered ${response.status}.`);
  return data;
}

function route() {
  const params = new URLSearchParams(location.hash.slice(1));
  const unit = params.get("unit") || "";
  const entry = params.get("entry") || "";
  const tab = params.get("tab") || (unit || entry ? "activity" : "overview");
  return { view: params.get("view") || "home", id: params.get("id") || "", tab, unit, entry };
}

function link(next) {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(next)) if (value) params.set(key, value);
  return "#" + params.toString();
}

function go(next) {
  location.hash = link(next);
}

function current(subject) {
  const to = known.states.get(subject.id);
  return to && subject.state === "open" ? { ...subject, state: to } : subject;
}

function subjects(kind) {
  return board.subjects.filter((s) => s.kind === kind).map(current);
}

function byID(id) {
  const subject = board.subjects.find((s) => s.id === id);
  if (subject) return current(subject);
  return known.subjects.find((k) => k.value.id === id && k.read >= reads.applied)?.value;
}

function ownerDecisions(scope) {
  return board.decisions.filter((d) => d.answerer === "owner" && (!scope || d.workgroup === scope || d.subject === scope));
}

const timeOfDay = new Intl.DateTimeFormat([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
const dayAndTime = new Intl.DateTimeFormat([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });

function clock(value) {
  if (!value) return "";
  const at = new Date(value);
  return at.toDateString() === new Date().toDateString() ? timeOfDay.format(at) : dayAndTime.format(at);
}

function typingIn(node) {
  const active = document.activeElement;
  return node.contains(active) && ["TEXTAREA", "INPUT", "SELECT", "FTL-INPUT"].includes(active.tagName);
}

function region(build, key) {
  const node = el("div", { class: "region" });
  let shown = null;
  const update = () => {
    const next = key ? key() : null;
    if ((key && next === shown) || typingIn(node)) return;
    shown = next;
    node.replaceChildren(...[build()].flat().filter((child) => child != null && child !== false));
  };
  update();
  return { node, update };
}

function focusDrawn(node) {
  Promise.resolve(node.updateComplete).then(() => node.isConnected && node.focus());
}

function failure(text) {
  return el("ftl-alert", { variant: "danger", text });
}

let boardTick = 0;
const scopeReads = new Map();
const scopeIndexes = new Map();
const documentTexts = new Map();
const documentReads = new Map();
const documentFailures = new Map();
const openFolds = new Set();

function readIndex(scope) {
  const held = scopeReads.get(scope);
  if (held && held.tick === boardTick) return held.promise;
  const tick = boardTick;
  const promise = call("GET", `/documents/${scope}`).then((data) => {
    const revisions = new Map(data.documents.map((d) => [d.path, d.revision]));
    if ((scopeIndexes.get(scope)?.tick ?? -1) <= tick) scopeIndexes.set(scope, { tick, revisions });
    return revisions;
  });
  scopeReads.set(scope, { tick, promise });
  promise.catch(() => scopeReads.get(scope)?.promise === promise && scopeReads.delete(scope));
  return promise;
}

function readText(scope, path, revision) {
  const key = `${scope}/${path}`;
  if (documentTexts.get(key)?.revision === revision) return Promise.resolve();
  const held = documentReads.get(key);
  if (held?.revision === revision) return held.promise;
  const promise = call("GET", `/documents/${scope}/${path}?revision=${revision}`)
    .then(
      (d) => {
        if (documentFailures.get(key) === revision) documentFailures.delete(key);
        if ((documentTexts.get(key)?.revision || 0) < d.revision) documentTexts.set(key, { revision: d.revision, content: d.content || "" });
      },
      () => documentFailures.set(key, revision),
    )
    .finally(() => documentReads.get(key)?.promise === promise && documentReads.delete(key));
  documentReads.set(key, { revision, promise });
  return promise;
}

function knownDocument(scope, path) {
  const index = scopeIndexes.get(scope);
  if (!index) return undefined;
  const revision = index.revisions.get(path);
  if (!revision) return null;
  const key = `${scope}/${path}`;
  const text = documentTexts.get(key);
  if (text?.revision === revision) return { revision, content: text.content };
  return { revision, earlier: text, failed: documentFailures.get(key) === revision && documentReads.get(key)?.revision !== revision };
}

function documentState(doc) {
  if (doc === undefined) return "reading";
  if (doc === null) return "missing";
  return JSON.stringify([doc.revision, doc.content !== undefined, doc.earlier?.revision ?? 0, doc.failed]);
}

function documentContent(doc, verb, show) {
  if (doc.content !== undefined) return [show(doc.content)];
  const instead = doc.earlier ? `this ${verb} revision ${doc.earlier.revision}` : "";
  const note = doc.failed
    ? failure(`Revision ${doc.revision} could not be read${instead && `, so ${instead}`}. It is read again when the board changes.`)
    : el("p", { class: "hint", role: "status", text: `Revision ${doc.revision} is being read.${instead && ` Until it arrives, ${instead}.`}` });
  return [note, doc.earlier && show(doc.earlier.content)];
}

function keeper() {
  const nodes = new Map();
  return (key, make) => {
    if (!nodes.has(key)) nodes.set(key, make());
    return nodes.get(key);
  };
}

function place(parent, children) {
  const list = children.filter(Boolean);
  if (list.length !== parent.children.length || list.some((node, i) => parent.children[i] !== node)) parent.replaceChildren(...list);
}

function followDocuments(className, wanted, draw) {
  const node = el("div", { class: className });
  const kept = keeper();
  let loaded = false;
  let failed = "";
  const paint = () => {
    const known = loaded || wanted().every(({ scope }) => scopeIndexes.has(scope));
    const shown = known ? draw(kept) : [kept("reading", () => el("p", { class: "hint", text: "Reading the documents…" }))];
    place(node, [failed && kept(`failed:${failed}`, () => failure(`${failed} The documents are read again when the board changes.`)), ...shown]);
  };
  const refresh = async () => {
    const list = wanted();
    try {
      await Promise.all(list.map(({ scope }) => readIndex(scope)));
      failed = "";
      loaded = true;
      paint();
      await Promise.all(wanted().map(({ scope, path }) => {
        const revision = scopeIndexes.get(scope)?.revisions.get(path);
        return revision && readText(scope, path, revision);
      }));
    } catch (e) {
      failed = e.message;
    }
    loaded = true;
    paint();
  };
  paint();
  refresh();
  return { node, refresh };
}

function documentFold(kept, key, path, title, signature, build) {
  const fold = kept(`fold:${key}`, () => {
    const summary = el("summary");
    const body = el("div", { class: "doc-body" });
    const node = el("details", { class: "doc-fold", "data-document": path, open: openFolds.has(key) }, summary, body);
    node.addEventListener("toggle", () => (node.open ? openFolds.add(key) : openFolds.delete(key)));
    return { node, summary, body, signature: undefined };
  });
  if (fold.summary.textContent !== title) fold.summary.textContent = title;
  if (fold.signature !== signature) {
    fold.signature = signature;
    fold.body.replaceChildren(...[build()].flat().filter(Boolean));
  }
  return fold.node;
}

function documentGroup(kept, key, heading, children) {
  const group = kept(`group:${key}`, () => ({ node: el("section", { class: "doc-group" }), heading: el("h3") }));
  if (group.heading.textContent !== heading) group.heading.textContent = heading;
  place(group.node, [group.heading, ...children]);
  return group.node;
}

function hintOnce(kept, text) {
  return kept(`hint:${text}`, () => el("p", { class: "hint", text }));
}

const planPath = "plan.json";
const documentPaths = ["spec.md", planPath];

function projectName(workstream) {
  return byID(workstream.project)?.name || workstream.name;
}

function parsedJSON(text) {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

function indentedJSON(text) {
  const value = parsedJSON(text);
  return value === undefined ? text : JSON.stringify(value, null, 2);
}

function isPlanPath(path) {
  return path === planPath || path.endsWith("/" + planPath);
}

const planKeys = ["units", "after"];
const unitKeys = ["id", "title", "task", "acceptance", "criteria", "depends_on", "footprint", "after"];
const foldedRunes = { "ſ": "S", "K": "K", "ı": "I", "İ": "I" };

function foldKey(key) {
  return [...key].map((c) => (c < "\x80" ? c.toUpperCase() : foldedRunes[c] || c)).join("");
}

function planFields(value, keys, where) {
  if (value === null || typeof value !== "object" || Array.isArray(value)) throw new Error(`${where} is not an object.`);
  const named = new Map(keys.map((key) => [foldKey(key), key]));
  const out = {};
  for (const [key, field] of Object.entries(value)) {
    const name = named.get(foldKey(key));
    if (!name) throw new Error(`${where} has a field the service does not know: ${key}.`);
    out[name] = field;
  }
  return out;
}

function planText(value, where) {
  if (value == null) return "";
  if (typeof value !== "string") throw new Error(`${where} is not text.`);
  return value;
}

function planList(value, where, numbers) {
  if (value == null) return [];
  if (!Array.isArray(value)) throw new Error(`${where} is not a list.`);
  return value.map((item) => {
    if (item == null) return numbers ? 0 : "";
    if (numbers ? !Number.isInteger(item) : typeof item !== "string") throw new Error(`${where} holds ${JSON.stringify(item)}, which is not ${numbers ? "a whole number" : "text"}.`);
    return item;
  });
}

function featurePlan(text) {
  let value;
  try {
    value = JSON.parse(text);
  } catch (e) {
    return { problem: `it is not JSON (${e.message}).` };
  }
  try {
    const top = planFields(value, planKeys, "The plan");
    if (top.units != null && !Array.isArray(top.units)) throw new Error("Its units are not a list.");
    const units = (top.units || []).map((unit, i) => {
      const fields = planFields(unit, unitKeys, `Unit ${i + 1}`);
      const where = (key) => `Unit ${i + 1}'s ${key}`;
      return {
        id: planText(fields.id, where("id")),
        title: planText(fields.title, where("title")),
        task: planText(fields.task, where("task")),
        acceptance: planList(fields.acceptance, where("acceptance")),
        criteria: planList(fields.criteria, where("criteria"), true),
        depends_on: planList(fields.depends_on, where("depends_on")),
        footprint: planList(fields.footprint, where("footprint")),
        after: planList(fields.after, where("after")),
      };
    });
    return { plan: { units, after: planList(top.after, "The plan's after") } };
  } catch (e) {
    return { problem: e.message };
  }
}

function itemText(value) {
  return typeof value === "string" ? value : JSON.stringify(value);
}

function labelled(label, value) {
  return el("div", { class: "pair" }, el("span", { class: "label", text: label }), value);
}

function codeList(items, empty) {
  return items?.length ? el("span", { class: "code-list" }, items.map((item) => el("code", { translate: "no", text: itemText(item) }))) : el("span", { class: "hint", text: empty });
}

function unitHead(unit, word) {
  return el("div", { class: "plan-unit-head" }, word && el("span", { class: "change-word", text: word }), el("code", { class: "plan-unit-id", translate: "no", text: unit.id }), unit.title && el("span", { class: "plan-unit-title", text: unit.title }));
}

function unitFields(unit) {
  return [
    unit.task && el("div", { class: "plan-task" }, renderMarkdown(unit.task)),
    el("div", { class: "plan-acceptance" }, el("span", { class: "label", text: "Acceptance" }), unit.acceptance.length ? el("ul", {}, unit.acceptance.map((item) => el("li", {}, markdownInline(item)))) : el("p", { class: "hint", text: "No acceptance items" })),
    el("div", { class: "pairs" }, labelled("Depends on", codeList(unit.depends_on, "Nothing")), labelled("Footprint", codeList(unit.footprint, "Not declared")), unit.criteria.length > 0 && labelled("Criteria", el("span", { text: unit.criteria.join(", ") })), unit.after.length > 0 && labelled("After", codeList(unit.after))),
  ];
}

function planView(plan) {
  return el(
    "div",
    { class: "plan" },
    plan.after.length > 0 && el("div", { class: "pairs" }, labelled("Delivered after", codeList(plan.after))),
    plan.units.length ? el("ol", { class: "plan-units", "aria-label": "Units, in plan order" }, plan.units.map((unit) => el("li", { class: "plan-unit", "data-unit": unit.id }, unitHead(unit), unitFields(unit)))) : el("p", { class: "hint", text: "The plan has no units." }),
  );
}

function jsonText(content) {
  return el("pre", { class: "doc-json", translate: "no", tabindex: "0" }, indentedJSON(content));
}

function unreadablePlan(which, problem) {
  return failure(`${which} cannot be read as a plan: ${problem}`);
}

function documentShown(path, content) {
  if (isPlanPath(path)) {
    const { plan, problem } = featurePlan(content);
    return plan ? planView(plan) : el("div", { class: "plan" }, unreadablePlan("This plan", problem), jsonText(content));
  }
  if (!path.endsWith(".json")) return renderMarkdown(content);
  return jsonText(content);
}

const diffSigns = { del: "−", add: "+", same: " " };

function diffRow(change, text) {
  const body = change === "del" ? el("del", {}, el("span", { class: "sr", text: "Removed: " }), text) : change === "add" ? el("ins", {}, el("span", { class: "sr", text: "Added: " }), text) : el("span", {}, text);
  return el("div", { class: "diff-line", "data-change": change }, el("span", { class: "diff-sign", "aria-hidden": "true", text: diffSigns[change] }), body);
}

function sequenceDiff(x, y) {
  const ids = new Map();
  const id = (item) => {
    if (!ids.has(item)) ids.set(item, ids.size);
    return ids.get(item);
  };
  const a = Int32Array.from(x, id);
  const b = Int32Array.from(y, id);
  const offset = a.length + b.length + 1;
  const forward = new Int32Array(2 * offset + 1);
  const backward = new Int32Array(2 * offset + 1);
  const ops = [];
  const middle = (a0, n, b0, m) => {
    const delta = n - m;
    const odd = (delta & 1) !== 0;
    forward[offset + 1] = 0;
    backward[offset + 1] = 0;
    for (let d = 0; ; d++) {
      for (let k = -d; k <= d; k += 2) {
        let i = k === -d || (k !== d && forward[offset + k - 1] < forward[offset + k + 1]) ? forward[offset + k + 1] : forward[offset + k - 1] + 1;
        let j = i - k;
        const si = i;
        const sj = j;
        while (i < n && j < m && a[a0 + i] === b[b0 + j]) {
          i++;
          j++;
        }
        forward[offset + k] = i;
        if (odd && k >= delta - d + 1 && k <= delta + d - 1 && i + backward[offset + delta - k] >= n) return [si, sj, i, j];
      }
      for (let k = -d; k <= d; k += 2) {
        let i = k === -d || (k !== d && backward[offset + k - 1] < backward[offset + k + 1]) ? backward[offset + k + 1] : backward[offset + k - 1] + 1;
        let j = i - k;
        const si = i;
        const sj = j;
        while (i < n && j < m && a[a0 + n - i - 1] === b[b0 + m - j - 1]) {
          i++;
          j++;
        }
        backward[offset + k] = i;
        if (!odd && k >= delta - d && k <= delta + d && i + forward[offset + delta - k] >= n) return [n - i, m - j, n - si, m - sj];
      }
    }
  };
  const walk = (a0, n, b0, m) => {
    while (n && m && a[a0] === b[b0]) {
      ops.push(["same", x[a0]]);
      a0++;
      b0++;
      n--;
      m--;
    }
    let tail = 0;
    while (tail < n && tail < m && a[a0 + n - 1 - tail] === b[b0 + m - 1 - tail]) tail++;
    n -= tail;
    m -= tail;
    if (!n || !m) {
      for (let i = 0; i < n; i++) ops.push(["del", x[a0 + i]]);
      for (let j = 0; j < m; j++) ops.push(["add", y[b0 + j]]);
    } else {
      const [si, sj, ei, ej] = middle(a0, n, b0, m);
      walk(a0, si, b0, sj);
      for (let i = si; i < ei; i++) ops.push(["same", x[a0 + i]]);
      walk(a0 + ei, n - ei, b0 + ej, m - ej);
    }
    for (let i = n; i < n + tail; i++) ops.push(["same", x[a0 + i]]);
  };
  walk(0, a.length, 0, b.length);
  const out = [];
  let removed = [];
  let added = [];
  const flush = () => {
    out.push(...removed, ...added);
    removed = [];
    added = [];
  };
  for (const op of ops) {
    if (op[0] === "same") {
      flush();
      out.push(op);
    } else (op[0] === "del" ? removed : added).push(op);
  }
  flush();
  return out;
}

function lineDiff(before, after) {
  return sequenceDiff(before ? before.split("\n") : [], after ? after.split("\n") : []);
}

const diffContext = 3;

function textDiff(before, after) {
  const ops = lineDiff(before, after);
  if (!ops.some(([change]) => change !== "same")) return el("p", { class: "hint", text: "The text did not change." });
  const near = ops.map(() => false);
  ops.forEach(([change], i) => {
    if (change === "same") return;
    for (let k = Math.max(0, i - diffContext); k <= Math.min(ops.length - 1, i + diffContext); k++) near[k] = true;
  });
  const rows = [];
  let hidden = [];
  const flush = () => {
    if (hidden.length > 1) rows.push(el("div", { class: "diff-gap", text: `${hidden.length} unchanged lines hidden` }));
    else rows.push(...hidden.map((line) => diffRow("same", line)));
    hidden = [];
  };
  ops.forEach(([change, line], i) => {
    if (!near[i]) {
      hidden.push(line);
      return;
    }
    flush();
    rows.push(diffRow(change, line));
  });
  flush();
  return el("div", { class: "diff", translate: "no" }, rows);
}

const planFieldNames = { id: "Id", title: "Title", task: "Task", acceptance: "Acceptance", criteria: "Criteria", depends_on: "Depends on", footprint: "Footprint", after: "After" };

function sameValue(a, b) {
  return JSON.stringify(a) === JSON.stringify(b);
}

function fieldChange(label, before, after) {
  let rows;
  if (Array.isArray(before)) {
    const old = before.map(itemText);
    const now = after.map(itemText);
    const sorted = (items) => JSON.stringify([...items].sort());
    rows = [sorted(old) === sorted(now) && el("p", { class: "hint", text: "The same items in a new order" }), ...sequenceDiff(old, now).map(([change, item]) => diffRow(change, item))];
  } else {
    rows = [before !== "" && diffRow("del", before), after !== "" && diffRow("add", after)];
  }
  return el("div", { class: "field-change", "data-changed-field": label }, el("span", { class: "label", text: label }), el("div", { class: "diff" }, rows));
}

function planDiff(before, after) {
  const old = new Map(before.units.map((unit) => [unit.id, unit]));
  const now = new Map(after.units.map((unit) => [unit.id, unit]));
  const changedKeys = (a, b) => unitKeys.filter((key) => !sameValue(a[key], b[key]));
  const blocks = [];
  const oldOrder = before.units.map((unit) => unit.id).filter((id) => now.has(id));
  const newOrder = after.units.map((unit) => unit.id).filter((id) => old.has(id));
  const afterChanged = !sameValue(before.after, after.after);
  const orderChanged = !sameValue(oldOrder, newOrder);
  if (afterChanged || orderChanged) {
    blocks.push(
      el(
        "section",
        { class: "plan-change", "data-change": "change" },
        el("div", { class: "plan-unit-head" }, el("span", { class: "change-word", text: "Changed" }), el("span", { class: "plan-unit-title", text: "The plan itself" })),
        afterChanged && fieldChange("Delivered after", before.after, after.after),
        orderChanged && fieldChange("Unit order", oldOrder, newOrder),
      ),
    );
  }
  let unchanged = 0;
  for (const unit of after.units) {
    const prior = old.get(unit.id);
    if (!prior) {
      blocks.push(el("section", { class: "plan-change", "data-change": "add", "data-unit": unit.id }, unitHead(unit, "Added"), unitFields(unit)));
      continue;
    }
    const fields = changedKeys(prior, unit);
    if (!fields.length) unchanged++;
    else blocks.push(el("section", { class: "plan-change", "data-change": "change", "data-unit": unit.id }, unitHead(unit, "Changed"), fields.map((key) => fieldChange(planFieldNames[key], prior[key], unit[key]))));
  }
  for (const unit of before.units) {
    if (!now.has(unit.id)) blocks.push(el("section", { class: "plan-change", "data-change": "del", "data-unit": unit.id }, unitHead(unit, "Removed")));
  }
  if (!blocks.length) return el("p", { class: "hint", text: "The plan did not change." });
  if (unchanged) blocks.push(el("p", { class: "diff-gap", text: unchanged === 1 ? "1 unit unchanged" : `${unchanged} units unchanged` }));
  return el("div", { class: "plan-diff" }, blocks);
}

function documentDiff(path, before, after) {
  if (isPlanPath(path)) {
    const old = before ? featurePlan(before) : { plan: { units: [], after: [] } };
    const now = featurePlan(after);
    if (old.plan && now.plan) return planDiff(old.plan, now.plan);
    return el("div", { class: "plan-diff" }, !old.plan && unreadablePlan("The approved plan", old.problem), !now.plan && unreadablePlan("The proposed plan", now.problem), textDiff(before && indentedJSON(before), indentedJSON(after)));
  }
  if (!path.endsWith(".json")) return textDiff(before, after);
  return textDiff(before && indentedJSON(before), indentedJSON(after));
}

const sealedStates = new Set(["sketched", "in-shed"]);

function ratifyDocuments(d) {
  const members = () => {
    const all = board.subjects.filter((s) => s.kind === "workstream" && s.workgroup === (d.workgroup || d.subject));
    const sealing = all.filter((s) => sealedStates.has(s.state));
    return sealing.length ? sealing : all;
  };
  return followDocuments(
    "decision-documents",
    () => members().flatMap((ws) => documentPaths.map((path) => ({ scope: ws.id, path }))),
    (kept) => {
      const folds = (ws) =>
        documentPaths.map((path) => {
          const doc = knownDocument(ws.id, path);
          if (doc === null) return hintOnce(kept, `${path} of ${projectName(ws)} is not drafted yet.`);
          if (!doc) return null;
          return documentFold(kept, `${d.id}:${ws.id}/${path}`, path, `${path}, revision ${doc.revision}`, documentState(doc), () => documentContent(doc, "shows", (text) => documentShown(path, text)));
        });
      const shown = members();
      return shown.length > 1 ? shown.map((ws) => documentGroup(kept, ws.id, projectName(ws), folds(ws))) : shown.flatMap(folds);
    },
  );
}

function revisionDocuments(d) {
  const changes = () => {
    const rev = byID(d.subject);
    if (!rev) return [];
    const scope = rev.data?.charter ? rev.project : rev.workstream;
    return [[scope, rev.data], ...Object.entries(rev.data?.members || {})].filter(([, change]) => change?.changed?.length);
  };
  return followDocuments(
    "decision-documents",
    () => changes().flatMap(([scope, change]) => change.changed.map((path) => ({ scope, path }))),
    (kept) => {
      const parts = changes();
      return parts.flatMap(([scope, change]) => {
        const folds = change.changed.map((path) => {
          const approved = knownDocument(scope, path);
          if (approved === undefined) return null;
          const proposed = change.proposed?.[path];
          const title = approved ? `${path}, compared with revision ${approved.revision}` : `${path}, compared with no approved revision`;
          return documentFold(kept, `${d.id}:${scope}/${path}`, path, title, JSON.stringify([documentState(approved), proposed ?? null]), () => {
            if (proposed == null) return el("p", { class: "hint", text: "The proposed text is not drafted yet." });
            return approved ? documentContent(approved, "compares with", (text) => documentDiff(path, text, proposed)) : documentDiff(path, "", proposed);
          });
        });
        const ws = byID(scope);
        return ws?.kind === "workstream" && (parts.length > 1 || scope !== byID(d.subject)?.workstream)
          ? [documentGroup(kept, scope, projectName(ws), folds)]
          : folds;
      });
    },
  );
}

const revisionKinds = new Set(["revision", "intent-revision"]);

function decisionDocuments(d) {
  if (d.kind === "ratify") return ratifyDocuments(d);
  if (revisionKinds.has(d.kind)) return revisionDocuments(d);
  return null;
}

function documentEntry(kept, scope, path) {
  const entry = kept(`entry:${scope}/${path}`, () => {
    const revision = el("span", { class: "doc-revision" });
    const body = el("div", { class: "doc-body" });
    return { node: el("article", { class: "document", "data-document": path, "data-scope": scope }, el("div", { class: "doc-head" }, el("span", { class: "mono doc-path", translate: "no", text: path }), revision), body), revision, body, signature: undefined };
  });
  const doc = knownDocument(scope, path);
  const signature = documentState(doc);
  if (entry.signature !== signature) {
    entry.signature = signature;
    entry.revision.textContent = doc === null ? "Not drafted yet" : doc ? `Revision ${doc.revision}` : "Reading…";
    entry.body.hidden = !doc;
    entry.body.replaceChildren(...(doc ? documentContent(doc, "shows", (text) => documentShown(path, text)).filter(Boolean) : []));
  }
  return entry.node;
}

function documentsTab(group, members) {
  const evidence = () => Array.from(scopeIndexes.get(group.id)?.revisions.keys() || []).filter((path) => path.startsWith("evidence/"));
  const reports = (kept) => evidence().map((path, i) => {
    const doc = knownDocument(group.id, path);
    if (!doc) return null;
    const question = doc.content?.split("\n", 1)[0];
    const title = question && question.length <= 100 ? question : `Investigation ${i + 1}`;
    return documentFold(kept, `${group.id}/${path}`, path, title, documentState(doc), () =>
      documentContent(doc, "shows", (text) => documentShown(path, title === question ? text.slice(question.length).trimStart() : text)),
    );
  });
  const view = followDocuments(
    "documents-tab",
    () => [...["brief.md", "engineering.md", ...evidence()].map((path) => ({ scope: group.id, path })), ...members().flatMap((ws) => documentPaths.map((path) => ({ scope: ws.id, path })))],
    (kept) => [
      documentGroup(kept, group.id, "Brief", [documentEntry(kept, group.id, "brief.md")]),
      knownDocument(group.id, "engineering.md") && documentGroup(kept, "engineering", "Shared design", [documentEntry(kept, group.id, "engineering.md")]),
      evidence().length > 0 && documentGroup(kept, "evidence", "Investigations", reports(kept)),
      ...members().map((ws) => documentGroup(kept, ws.id, projectName(ws), documentPaths.map((path) => documentEntry(kept, ws.id, path)))),
    ],
  );
  return { node: view.node, update: view.refresh };
}

const tones = {
  handed: ["live", "bolt", "drafting"],
  sketched: ["live", "bolt", "sketched"],
  "in-shed": ["live", "bolt", "in debate"],
  ratified: ["live", "bolt", "sealing"],
  building: ["live", "bolt", "building"],
  delivered: ["waiting", "check", "pull request open"],
  open: ["waiting", "standby", "open"],
  started: ["live", "bolt", "started"],
};

const badgeVariants = { live: "blue", waiting: "yellow", needs: "accent", failed: "red" };

function needsOwner(subject) {
  return ownerDecisions().some((d) => d.subject === subject.id || (subject.kind === "workstream" && d.workstream === subject.id) || (subject.kind === "workgroup" && d.workgroup === subject.id));
}

function tone(subject) {
  if (needsOwner(subject)) return ["needs", "warning", "needs you"];
  if (subject.state === "assembled") return ["live", "bolt", subject.data?.direct ? "using prior approval" : "final review"];
  return tones[subject.state] || ["", "standby", subject.state];
}

function statePill(subject, slot) {
  const [name, , word] = tone(subject);
  return el("ftl-badge", { class: "state", slot, "data-tone": name, variant: badgeVariants[name] || false, solid: name === "needs", text: word });
}

const confirmDialog = document.getElementById("confirm");
document.getElementById("confirm-cancel").addEventListener("click", () => confirmDialog.close("cancel"));
document.getElementById("confirm-action").addEventListener("click", () => confirmDialog.close("confirm"));

function iconButton(action, label, variant = "default") {
  const paths = {
    edit: "M4 16 16 4l4 4L8 20H4z M13 7l4 4",
    save: "M4 4h13l3 3v13H4z M8 4v6h8V4 M8 20v-6h8v6",
    cancel: "M5 5l14 14M19 5 5 19",
    delete: "M3 6h18M9 6V3h6v3M6 6l1 15h10l1-15M10 10v7M14 10v7",
  };
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("aria-hidden", "true");
  const path = document.createElementNS(svg.namespaceURI, "path");
  path.setAttribute("d", paths[action]);
  svg.append(path);
  return el("ftl-button", { class: "icon-action", variant, size: "sm", title: label, "aria-label": label, "data-action": action }, svg);
}

function confirmDanger(title, consequence, action) {
  confirmDialog.heading = title;
  document.getElementById("confirm-consequence").textContent = consequence;
  document.getElementById("confirm-action").textContent = action;
  confirmDialog.show();
  return new Promise((resolve) => confirmDialog.addEventListener("ftl-close", (e) => resolve(e.detail.value === "confirm"), { once: true }));
}

const abandonConsequence = "The workstream and everything the factory recorded for it are deleted. Your branch and pull request are left as they are.";
const stuckKinds = new Set(["work-stuck", "stalled", "budget", "storage-repair"]);

const documentKinds = new Set(["shed-outcome", "ratify", "revision", "intent-revision"]);
const rawOpen = new Map();
const answerDrafts = new Map();
const recommenders = { jev: "Jev recommends", owner: "Your words" };

function summarised(d) {
  return d.recommendation_by === "manager" && Boolean(d.recommendation);
}

function documentLead(d) {
  const departures = d.departures || [];
  const others = !summarised(d) && d.recommendation;
  return el(
    "div",
    { class: "summary-block" },
    d.kind === "intent-revision" &&
      (departures.length
        ? el("div", { class: "departures", "data-field": "departures" }, el("p", { class: "part-label", text: "Departs from the brief" }), el("ul", {}, departures.map((line) => el("li", {}, markdownInline(line)))))
        : el("p", { class: "departures none", "data-field": "departures", text: "Nothing departs from the brief" })),
    summarised(d)
      ? el("div", { class: "recommendation", "data-field": "summary" }, el("p", { class: "part-label", text: "The manager's summary" }), renderMarkdown(d.recommendation))
      : el("p", { class: "no-summary", "data-field": "summary", text: d.detail ? "The manager gave no summary. What the agents wrote is below." : "The manager gave no summary." }),
    others && el("div", { class: "recommendation" }, recommenders[d.recommendation_by] && el("p", { class: "part-label", text: recommenders[d.recommendation_by] }), renderMarkdown(d.recommendation)),
    d.spend && el("p", { class: "spend", "data-field": "spend", text: d.spend })
  );
}

function rawDetail(d) {
  if (!d.detail) return null;
  const fold = el("details", { class: "raw", "data-field": "detail", open: rawOpen.has(d.id) ? rawOpen.get(d.id) : !summarised(d) }, el("summary", { text: "What the agents wrote" }), el("div", { class: "detail" }, renderMarkdown(d.detail)));
  fold.addEventListener("toggle", () => rawOpen.set(d.id, fold.open));
  return fold;
}

function decisionCard(d) {
  const subject = byID(d.subject);
  const error = el("p", { class: "field-error", role: "alert" });
  const note = el("ftl-input", { class: "prose-field", name: "answer", label: "Your words", placeholder: "Write your answer or note…", multiline: true, rows: 3, autocomplete: "off" });
  let draft = answerDrafts.get(d.id);
  note.value = draft?.text ?? "";
  note.hidden = !draft;
  function saveDraft(prefilledFor) {
    draft = { text: note.value, prefilledFor };
    answerDrafts.set(d.id, draft);
  }
  note.addEventListener("input", () => saveDraft());
  const choices = el("ftl-choice-list", { class: "choices" });
  for (const o of d.options || []) {
    const destroys = o.move === "gone" || o.name === "abandon";
    const recommended = Boolean(d.recommended) && o.name === d.recommended;
    const canPrefill = o.text && recommended && summarised(d) && d.recommendation.trim();
    const choice = el("ftl-choice", { value: o.name, variant: destroys ? "danger" : recommended ? "special" : false, "data-option": o.name }, o.label, recommended && el("ftl-badge", { class: "recommended", variant: "blue", text: "Recommended" }));
    choice.addEventListener("ftl-choose", async () => {
      const switching = draft?.prefilledFor && draft.prefilledFor !== o.name;
      if (o.text && (note.hidden || switching || (!draft && canPrefill))) {
        if (canPrefill) {
          note.value = d.recommendation;
          saveDraft(o.name);
        } else if (switching) {
          note.value = "";
          draft = undefined;
          answerDrafts.delete(d.id);
        }
        note.hidden = false;
        note.focus();
        return;
      }
      const text = switching ? "" : note.value.trim();
      if (o.text && !o.optional && !text) {
        error.textContent = "Write the text this option carries, then choose it again.";
        note.focus();
        return;
      }
      if (destroys && !(await confirmDanger("Abandon this work?", abandonConsequence, "Abandon"))) return;
      choice.disabled = true;
      try {
        await call("POST", `/decisions/${d.id}/answer`, { option: o.name, text });
        answerDrafts.delete(d.id);
      } catch (e) {
        error.textContent = e.message;
        choice.disabled = false;
      }
    });
    choices.append(choice);
  }
  const passed = (d.passed || []).map((p) => el("div", { class: "pair" }, el("span", { class: "label", text: p.by === "jev" ? "Passed by Jev" : `Passed by the ${p.by}` }), el("span", { text: p.why })));
  const documents = decisionDocuments(d);
  const lead = documentKinds.has(d.kind) ? documentLead(d) : [d.detail && el("div", { class: "detail" }, renderMarkdown(d.detail)), d.recommendation && el("div", { class: "recommendation" }, renderMarkdown(d.recommendation))];
  const node = el(
    "article",
    { class: "decision", "data-kind": d.kind, "data-decision": d.id },
    el(
      "ftl-panel",
      { heading: d.kind.replaceAll("-", " "), variant: stuckKinds.has(d.kind) ? "danger" : "event" },
      el("p", { class: "question", text: d.question }),
      lead,
      documents?.node,
      note,
      choices,
      error,
      documentKinds.has(d.kind) && rawDetail(d),
      el(
        "details",
        { class: "footnote" },
        el("summary", { text: "How this reached you" }),
        passed,
        subject && el("div", { class: "pair" }, el("span", { class: "label", text: `About the ${subject.kind}` }), el("span", { text: subject.name })),
        el("div", { class: "pair" }, el("span", { class: "label", text: "Decision" }), el("span", { class: "mono", translate: "no", text: d.id }))
      )
    )
  );
  return { node, documents };
}

function decisionsRegion(scope) {
  const node = el("div", { class: "region" });
  const list = el("div", { class: "decisions" });
  let cards = new Map();
  const build = () => {
    const next = new Map();
    for (const d of ownerDecisions(scope)) {
      const key = JSON.stringify(d);
      const held = cards.get(d.id);
      next.set(d.id, held?.key === key ? held : { key, ...decisionCard(d) });
    }
    cards = next;
    place(list, [...cards.values()].map((card) => card.node));
    place(node, [cards.size > 0 && list]);
  };
  build();
  return {
    node,
    update: () => {
      if (!typingIn(node)) build();
      cards.forEach((card) => card.documents?.refresh());
    },
  };
}

const inProgress = new Set(["implementing", "checking", "reviewing", "approved"]);
const meterWords = { powered: "merged", ion: "in progress", off: "planned", damaged: "stuck" };

function unitPower(unit, pending) {
  if (unit.state === "removed") return ["removed", "removed"];
  const decision = board.decisions.find((d) => d.subject === unit.id);
  const failed = board.operations.find((o) => o.subject === unit.id && o.error);
  if (decision && (stuckKinds.has(decision.kind) || decision.kind === "unit-stuck")) return ["damaged", "stuck, waits on a decision"];
  if (failed) return ["damaged", failed.error];
  if (decision) return ["ion", "waits on a decision"];
  if (unit.state === "merged") return ["powered", "merged"];
  if (inProgress.has(unit.state)) return ["ion", unit.state];
  const awaited = unit.state === "planned" ? (unit.data?.after || []).filter((p) => pending.includes(p)) : [];
  return ["off", awaited.length ? `waits for ${awaited.join(" and ")} to merge` : unit.state];
}

function unitSummary(workstream) {
  const units = board.subjects.filter((s) => s.kind === "unit" && s.workstream === workstream.id);
  const pending = board.subjects.filter((s) => s.kind === "edge" && s.workstream === workstream.id && s.state === "waiting").map((s) => s.data?.project);
  const counts = { powered: 0, ion: 0, off: 0, damaged: 0 };
  const rows = units.map((unit) => {
    const [power, word] = unitPower(unit, pending);
    if (power in counts) counts[power]++;
    return { unit, power, word };
  });
  const legend = Object.entries(counts).filter(([, count]) => count).map(([power, count]) => ({ power, text: `${count} ${meterWords[power]}` }));
  return { counts, rows, legend };
}

function meterRow(workstream) {
  const name = projectName(workstream);
  const { counts, legend } = unitSummary(workstream);
  const capacity = counts.powered + counts.ion + counts.off + counts.damaged;
  const words = legend.map((item) => item.text).join(", ") || "No units yet";
  const meter = el("ftl-power", { orientation: "horizontal", "aria-hidden": "true", capacity, power: counts.powered + counts.ion, ion: counts.ion, damaged: counts.damaged });
  meter.style.setProperty("--units", Math.max(1, capacity));
  return el(
    "div",
    { class: "meter-row", "data-meter": workstream.id, role: "meter", "aria-label": `${name}: ${words}`, "aria-valuemax": capacity, "aria-valuenow": counts.powered },
    el("span", { class: "meter-name", text: name }),
    meter,
  );
}

function unitWaitsOn(unit) {
  const decision = board.decisions.find((d) => d.subject === unit.id);
  if (decision) return `${decision.kind === "unit-stuck" ? "stuck, waits on" : "waits on"} ${decision.answerer === "owner" ? "you" : `the ${decision.answerer}`}`;
  const failed = board.operations.find((o) => o.subject === unit.id && o.error);
  if (failed) return failed.error;
  const turns = board.turns.filter((t) => t.subject === unit.id);
  const running = turns.find((t) => t.state === "running");
  if (running) return running.type === "check-unit" ? "checks are running" : `${running.role} is working`;
  if (turns.length) return `waits for a free ${turns[0].role} session`;
  const operation = board.operations.find((o) => o.subject === unit.id);
  if (operation) return operation.action === "unit-checks" ? "checks are running" : operation.action.replaceAll("-", " ");
  return "";
}

function unitsInProgress(rows) {
  const items = rows.filter((row) => row.power === "ion" || row.power === "damaged").map(({ unit, power }) => {
    const sent = unit.data?.send_backs || 0;
    const waits = unitWaitsOn(unit);
    return el(
      "li",
      { class: "progress-row", "data-power": power, "data-unit": unit.id },
      el("span", { class: "swatch", "aria-hidden": "true" }),
      el("a", { class: "progress-unit", href: link({ ...route(), tab: "activity", unit: unit.name, entry: "" }), text: unit.name }),
      el("span", { class: "unit-state", text: unit.state }),
      waits && el("span", { class: "progress-detail", text: waits }),
      sent > 0 && el("span", { class: "progress-detail", text: sent === 1 ? "sent back once" : `sent back ${sent} times` }),
    );
  });
  if (!items.length) return null;
  return el("section", { class: "in-progress", "aria-label": "Units in progress" }, el("h3", { text: "In progress" }), el("ul", {}, items));
}

const unitsOpen = new Set();

function unitList(workstream, rows, selected) {
  if (!rows.length) return null;
  const items = rows.map(({ unit, power, word }) => el("li", {}, el("a", { class: "unit", href: link({ ...route(), tab: "activity", unit: unit.name, entry: "" }), "data-power": power, "aria-current": selected === unit.name ? "true" : false }, el("span", { class: "swatch", "aria-hidden": "true" }), el("span", { class: "unit-name", text: unit.name }), el("span", { class: "unit-state", text: word }))));
  const fold = el("details", { class: "units-fold", open: unitsOpen.has(workstream.id) || rows.some((row) => row.unit.name === selected) }, el("summary", { text: rows.length === 1 ? "1 unit" : `${rows.length} units` }), el("ul", { class: "units", "aria-label": "Units, in plan order" }, items));
  fold.addEventListener("toggle", () => (fold.open ? unitsOpen.add(workstream.id) : unitsOpen.delete(workstream.id)));
  return fold;
}

function waitsOn(subject) {
  const decision = board.decisions.find((d) => d.subject === subject.id || d.workstream === subject.id);
  if (decision) return `waits on the ${decision.answerer}`;
  const turn = board.turns.find((t) => t.workstream === subject.id && t.state === "running");
  if (turn) return `${turn.role} is working`;
  const operation = board.operations.find((o) => o.workstream === subject.id);
  if (operation) return operation.error || operation.action.replaceAll("-", " ");
  return "";
}

const dollars = new Intl.NumberFormat([], { style: "currency", currency: "USD" });
const hoursSpent = new Intl.NumberFormat([], { maximumFractionDigits: 1 });

function budgetOf(ws) {
  const d = ws.data || {};
  if (!d.started) return null;
  const spent = d.ran_hours || 0;
  const over = (d.budget_hours > 0 && spent >= d.budget_hours) || (d.budget_usd > 0 && (d.cost_usd || 0) >= d.budget_usd);
  const pair = (label, value) => el("div", { class: "pair" }, el("span", { class: "label", text: label }), el("span", { text: value }));
  return el(
    "div",
    { class: "pairs budget", "data-over": over ? "true" : false },
    pair("Built", d.direct ? "Straight from the brief" : "From a plan of units"),
    pair("Time", d.budget_hours > 0 ? `${hoursSpent.format(spent)} of ${hoursSpent.format(d.budget_hours)} hours` : `${hoursSpent.format(spent)} hours, no limit`),
    pair("Cost", d.budget_usd > 0 ? `${dollars.format(d.cost_usd || 0)} of ${dollars.format(d.budget_usd)}` : `${dollars.format(d.cost_usd || 0)}, no limit`),
  );
}

function workstreamBlock(ws, selectedUnit) {
  const pr = ws.data?.pull_request;
  const error = el("p", { class: "field-error", role: "alert" });
  const abandon = el("ftl-button", { size: "sm", variant: "danger", text: "Abandon" });
  abandon.addEventListener("click", async () => {
    if (!(await confirmDanger(`Abandon ${ws.name}?`, abandonConsequence, "Abandon"))) return;
    try {
      await call("POST", "/transition", { subject: ws.id, to: "gone", note: "abandoned by the owner" });
    } catch (e) {
      error.textContent = e.message;
    }
  });
  const waits = waitsOn(ws);
  const { rows, legend } = unitSummary(ws);
  return el(
    "section",
    { class: "workstream", "data-workstream": ws.id },
    el(
      "ftl-panel",
      { heading: projectName(ws) },
      statePill(ws, "actions"),
      waits && el("p", { class: "hint", text: waits }),
      ws.data?.status && el("p", { class: "status", text: ws.data.status }),
      budgetOf(ws),
      legend.length
        ? el("ul", { class: "legend" }, legend.map(({ power, text }) => el("li", { "data-power": power }, el("span", { class: "swatch", "aria-hidden": "true" }), text)))
        : el("p", { class: "hint", text: "No units yet" }),
      unitsInProgress(rows),
      unitList(ws, rows, selectedUnit),
      error,
      el("div", { slot: "footer", class: "workstream-actions" },
        el("span", { class: "mono subject-id", translate: "no", text: ws.id }),
        pr && el("ftl-button", { size: "sm", href: pr.url, target: "_blank", text: `Pull request ${pr.number}${pr.ready ? "" : " (draft)"}` }),
        abandon,
      ),
    )
  );
}

let dictation = false;
call("GET", "/health").then((h) => (dictation = !!h.dictation)).catch(() => {});

function dictate(input, error) {
  if (!dictation || !navigator.mediaDevices || !window.MediaRecorder) return null;
  const button = el("ftl-button", { text: "Dictate" });
  let recorder = null;
  button.addEventListener("click", async () => {
    if (recorder) {
      recorder.stop();
      return;
    }
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      const chunks = [];
      recorder = new MediaRecorder(stream);
      recorder.addEventListener("dataavailable", (e) => chunks.push(e.data));
      recorder.addEventListener("stop", async () => {
        stream.getTracks().forEach((track) => track.stop());
        const type = recorder.mimeType || "audio/webm";
        recorder = null;
        button.pulse = false;
        button.textContent = "Transcribing…";
        button.disabled = true;
        try {
          const response = await fetch(api + "/transcribe", { method: "POST", headers: { "Content-Type": type }, body: new Blob(chunks, { type }) });
          const data = await response.json();
          if (!response.ok) throw new Error(data?.error?.message || "The recording could not be transcribed. Record it again.");
          input.value = (input.value ? input.value.trimEnd() + " " : "") + data.text;
          input.dispatchEvent(new Event("input"));
          input.focus();
        } catch (e) {
          error.textContent = e.message;
        }
        button.textContent = "Dictate";
        button.disabled = false;
      });
      recorder.start();
      button.pulse = true;
      button.textContent = "Stop";
    } catch (e) {
      error.textContent = "The microphone is not available: " + e.message;
    }
  });
  return button;
}

function atLatest() {
  return main.scrollHeight - main.scrollTop - main.clientHeight < 160;
}

function answered(m) {
  return el(
    "div",
    { class: "entry", "data-from": "owner", "data-answered": m.answer.decision },
    el("div", { class: "who" }, el("span", { class: "from", text: "owner" }), el("span", { text: clock(m.at) }), el("span", { text: "answered" })),
    el("div", { class: "text asked" }, renderMarkdown(m.answer.question || "")),
    el("div", { class: "text" }, el("strong", { text: m.answer.label || m.answer.option }), m.answer.text && renderMarkdown(m.answer.text)),
  );
}

function toLatest(node, tries) {
  if (!node.isConnected) return;
  main.scrollTop = main.scrollHeight;
  if (tries > 0) requestAnimationFrame(() => toLatest(node, tries - 1));
}

function conversation({ path, sendPath, to, milestones, above, onRead }) {
  const thread = el("div", { class: "thread", "aria-live": "polite" }, el("p", { class: "hint", text: "Loading…" }));
  const input = el("ftl-input", { class: "prose-field", name: "message", label: `Message to the ${to}`, placeholder: `Write to the ${to}…`, multiline: true, rows: 3, autocomplete: "off" });
  input.value = drafts[sendPath] || "";
  input.addEventListener("input", () => (drafts[sendPath] = input.value));
  const error = el("p", { class: "field-error", role: "alert" });
  const send = el("ftl-button", { variant: "primary", text: "Send" });
  let shown = null;
  async function update() {
    try {
      const [data, marks] = await Promise.all([call("GET", path), milestones ? milestones().catch(() => []) : []]);
      if (!thread.isConnected) return;
      const key = JSON.stringify([data.messages, marks.map((m) => m.seq)]);
      if (key === shown) return;
      const follow = shown === null || atLatest();
      shown = key;
      const entries = [
        ...data.messages.map((m) => ({
          at: m.at,
          node: el("div", { class: "entry", "data-from": m.from }, el("div", { class: "who" }, el("span", { class: "from", text: m.from }), el("span", { text: clock(m.at) }), (m.state === "queued" || m.state === "running") && el("span", { text: "not read yet" })), el("div", { class: "text" }, renderMarkdown(m.text || ""))),
        })),
        ...marks.map((m) => ({ at: m.at, node: m.answer ? answered(m) : el("a", { class: "milestone", href: m.href }, el("span", { text: m.text }), el("span", { text: clock(m.at) })) })),
      ].sort((a, b) => new Date(a.at) - new Date(b.at));
      thread.replaceChildren(...(entries.length ? entries.map((e) => e.node) : [el("p", { class: "hint", text: `Nothing has been said yet. Write to the ${to} to start.` })]));
      if (follow) main.scrollTop = main.scrollHeight;
      onRead?.(data.messages);
    } catch (e) {
      thread.replaceChildren(failure(`${e.message} The conversation is read again when the board changes.`));
    }
  }
  async function submit() {
    if (!input.value.trim() || send.disabled) return;
    send.disabled = true;
    error.textContent = "";
    try {
      await call("POST", sendPath, { text: input.value.trim() });
      input.value = "";
      delete drafts[sendPath];
      await update();
      if (thread.isConnected) main.scrollTop = main.scrollHeight;
    } catch (e) {
      error.textContent = e.message;
    }
    send.disabled = false;
  }
  send.addEventListener("click", submit);
  input.addEventListener("keydown", (e) => {
    if (e.key !== "Enter" || e.isComposing || e.keyCode === 229) return;
    if (!e.metaKey && !e.ctrlKey && (e.shiftKey || e.altKey)) return;
    e.preventDefault();
    if (!e.repeat) submit();
  });
  update();
  return { node: el("div", { class: "conversation" }, thread, above, el("div", { class: "composer" }, input, el("div", { class: "form-actions" }, dictate(input, error), send)), error), update };
}

const folded = new Set(["turn", "operation", "check"]);

function activity(members, unit, entry) {
  const unitSubject = unit && board.subjects.find((s) => s.kind === "unit" && s.name === unit && members.some((m) => m.id === s.workstream));
  const logs = members.map((m) => {
    const log = el("div", { class: "activity-log" }, el("p", { class: "hint", text: "Loading…" }));
    const more = el("ftl-button", { size: "sm", text: "Load more", hidden: true });
    const events = [];
    let after = 0;
    let loading = false;
    function draw() {
      const rows = [];
      let run = [];
      const flush = () => {
        if (run.length >= 3) rows.push(el("details", { class: "fold", open: run.some((r) => r.dataset.seq === entry) }, el("summary", { text: `${run.length} events` }), run));
        else rows.push(...run);
        run = [];
      };
      for (const e of events) {
        const row = el("div", { class: "event", id: `entry-${e.seq}`, "data-seq": String(e.seq), "data-current": String(e.seq) === entry ? "true" : false }, el("span", { class: "at", text: clock(e.at) }), el("span", { class: "actor", text: e.actor || e.kind }), el("span", { class: "what", text: e.summary }));
        if (folded.has(e.kind)) run.push(row);
        else {
          flush();
          rows.push(row);
        }
      }
      flush();
      log.replaceChildren(...(rows.length ? rows : [el("p", { class: "hint", text: "Nothing has happened here yet." })]));
    }
    async function load() {
      if (loading) return;
      loading = true;
      try {
        const data = await call("GET", `/history/${m.id}?after=${after}&limit=200`);
        for (const e of data.events) {
          after = e.seq;
          if (!unitSubject || e.subject === unitSubject.id) events.push(e);
        }
        more.hidden = data.events.length < 200;
        if (data.events.length || !log.querySelector(".event, .fold")) draw();
      } catch (e) {
        log.replaceChildren(failure(`${e.message} Reload the page to read the activity again.`));
      }
      loading = false;
    }
    more.addEventListener("click", load);
    const ready = load().then(async () => {
      for (let pages = 0; !more.hidden && !events.some((e) => String(e.seq) === entry) && pages < 20; pages++) await load();
    });
    const project = byID(m.project);
    return { node: el("section", { class: "member-activity" }, members.length > 1 && el("h3", { text: project ? project.name : m.name }), log, more), ready, update: () => more.hidden && load() };
  });
  const showing = unit && el("p", { class: "hint" }, `Showing unit ${unit}. `, el("a", { href: link({ ...route(), unit: "", entry: "" }), text: "Show everything" }));
  const node = el("div", { class: "activity" }, showing, logs.map((l) => l.node));
  Promise.all([...logs.map((l) => l.ready), document.fonts.ready]).then(() => {
    if (entry) document.getElementById(`entry-${entry}`)?.scrollIntoView({ block: "center" });
    else toLatest(node, 12);
  });
  return { node, update: () => logs.forEach((l) => l.update()) };
}

function home(r) {
  const decisions = decisionsRegion("");
  if (r.id) requestAnimationFrame(() => decisions.node.querySelector(`[data-decision="${CSS.escape(r.id)}"]`)?.scrollIntoView({ block: "center" }));
  const empty = region(() => (ownerDecisions().length ? null : el("p", { class: "hint", text: "Nothing waits on you. A decision that is yours to make appears here." })));
  return { node: el("div", { class: "view" }, el("div", { class: "view-head" }, el("h2", { text: "Needs you" })), decisions.node, empty.node), update: () => (decisions.update(), empty.update()) };
}

function gone(id, text) {
  return { node: el("div", { class: "view" }, el("p", { class: "hint", text })), update: () => byID(id) && render(true) };
}

function conversationMarker(id, path) {
  const key = `conversation:${id}`;
  const tab = el("ftl-tab", { panel: "conversation", text: "Conversation" });
  const newer = (at, seen) => at.replace(/Z$/, "") > seen.replace(/Z$/, "");
  let read = 0;
  function markSeen(messages) {
    const seen = localStorage.getItem(key) || "";
    const newest = messages.reduce((latest, message) => newer(message.at, latest) ? message.at : latest, seen);
    if (newest !== seen) localStorage.setItem(key, newest);
  }
  async function update() {
    const request = ++read;
    const data = await call("GET", path).catch(() => null);
    if (!data?.messages || request !== read || !tab.isConnected) return;
    const seen = localStorage.getItem(key) || "";
    const count = data.messages.filter((message) => message.from !== "owner" && newer(message.at, seen)).length;
    tab.textContent = "Conversation";
    if (count) tab.append(el("ftl-badge", { variant: "blue" }, String(count), el("span", { class: "sr", text: " unread messages" })));
  }
  return { tab, markSeen, update };
}

function workgroupView(r) {
  const group = byID(r.id);
  if (!group) return gone(r.id, "This work is finished and has been deleted.");
  const members = () => board.subjects.filter((s) => s.kind === "workstream" && s.workgroup === group.id);
  const head = region(() => {
    const current = byID(group.id) || group;
    return el("div", { class: "view-head" }, el("h2", { text: current.name }), statePill(current));
  });
  const changes = () => JSON.stringify([members(), board.subjects.filter((s) => s.kind === "unit" && s.workgroup === group.id).map((u) => [u.id, u.state, u.data?.send_backs]), board.decisions.map((d) => [d.id, d.answerer]), board.turns.map((t) => [t.id, t.state]), board.operations.map((o) => [o.id, o.state, o.error])]);
  const meters = region(() => el("div", { class: "meters" }, members().map(meterRow)), changes);
  const header = el("div", { class: "overview workgroup-head" }, head.node, meters.node);
  const decisions = decisionsRegion(group.id);
  const shownTab = ["overview", "activity", "documents"].includes(r.tab) ? r.tab : "conversation";
  const path = `/workgroups/${group.id}/conversation`;
  const marker = conversationMarker(group.id, path);
  const milestones = async () => {
    const [moves, answers] = await Promise.all([call("GET", `/history/${group.id}?kind=transition&limit=200`), call("GET", `/history/${group.id}?kind=decision-answered&limit=200`)]);
    return [
      ...moves.events
        .filter((e) => e.body?.subject_kind === "workstream" && e.body.from)
        .map((e) => {
          const project = byID(e.project);
          const word = (tones[e.body.to] || ["", "", e.body.to === "gone" ? "finished" : e.body.to])[2];
          return { seq: e.seq, at: e.at, text: `${project ? project.name : "The workstream"}: ${word}`, href: link({ ...r, tab: "activity", unit: "", entry: String(e.seq) }) };
        }),
      ...answers.events.filter((e) => e.body?.by === "owner").map((e) => ({ seq: e.seq, at: e.at, answer: e.body })),
    ];
  };
  let body;
  if (shownTab === "overview") {
    body = region(() => [
      el("div", { class: "workstreams" }, members().map((member) => workstreamBlock(member, r.unit))),
      el("p", { class: "meta" }, "Workgroup", el("span", { class: "mono", translate: "no", text: group.id })),
    ], changes);
  } else if (shownTab === "activity") body = activity(members(), r.unit, r.entry);
  else if (shownTab === "documents") body = documentsTab(group, members);
  else body = conversation({ path, sendPath: `/workgroups/${group.id}/message`, to: "manager", milestones, above: decisions.node, onRead: marker.markSeen });
  if (shownTab !== "conversation") marker.update();
  const tabs = el(
    "ftl-tabs",
    { class: "tabs", value: shownTab, sticky: true },
    el("ftl-tab", { panel: "overview", text: "Overview" }),
    marker.tab,
    el("ftl-tab", { panel: "activity", text: "Activity" }),
    el("ftl-tab", { panel: "documents", text: "Documents" }),
    el("ftl-tab-panel", { name: shownTab }, shownTab !== "conversation" && decisions.node, body.node),
  );
  tabs.addEventListener("ftl-tab-show", (e) => go({ ...r, tab: e.detail.name, unit: "", entry: "" }));
  const view = el("div", { class: "view" }, header, tabs);
  new ResizeObserver(([entry]) => view.style.setProperty("--overview-height", `${Math.floor(entry.borderBoxSize[0].blockSize)}px`)).observe(header);
  new ResizeObserver(() => tabs.querySelector("ftl-tab[active]")?.scrollIntoView({ block: "nearest", inline: "nearest", container: "nearest" })).observe(marker.tab);
  return {
    node: view,
    update: () => {
      if (!byID(group.id)) return render(true);
      head.update();
      meters.update();
      if (shownTab !== "conversation") marker.update();
      decisions.update();
      body.update();
    },
  };
}

function designView(r) {
  const session = byID(r.id);
  if (!session) return gone(r.id, "This design session is finished and has been deleted.");
  const error = el("p", { class: "field-error", role: "alert" });
  const brief = el("div", { class: "brief-bar" });
  const planFirst = el("ftl-checkbox", { id: "design-plan", name: "plan", text: "Plan it first" });
  const start = el("ftl-button", { variant: "primary", text: "Start this work" });
  const queue = el("ftl-button", { id: "design-queue", text: "Queue this work" });
  const controls = el("div", { class: "start-row" }, planFirst, queue, start);
  let revision = null;
  let busy = false;
  let recheck = -1;
  let followStartAfter = null;
  let briefOpen = !!session.data?.from_queue;
  function offer() {
    const open = byID(session.id)?.state === "open";
    controls.hidden = !open;
    start.disabled = queue.disabled = busy || !open || revision === null || reads.applied <= recheck;
  }
  const act = (button, path, to, after) => async () => {
    if (busy) return;
    busy = true;
    error.textContent = "";
    offer();
    try {
      const out = await call("POST", `/design/${session.id}/${path}`, { revision, plan: planFirst.checked });
      known.states.set(session.id, to);
      after(out);
      busy = false;
      render(false);
      refresh();
      return;
    } catch (e) {
      error.textContent = e.message;
      recheck = reads.started;
      busy = false;
      offer();
      await refresh();
    }
    offer();
    if (!button.disabled) button.focus();
  };
  start.addEventListener(
    "click",
    act(start, "start", "started", () => {
      followStartAfter = reads.started;
    }),
  );
  queue.addEventListener(
    "click",
    act(queue, "queue", "ready", (item) => {
      known.queued.push({ item, read: reads.started });
      go({ view: "queue", id: session.id });
    }),
  );
  async function readBrief() {
    if (typingIn(brief)) return;
    try {
      const d = await call("GET", `/documents/${session.id}/brief.md`);
      if (revision !== null && d.revision <= revision) return;
      revision = d.revision;
      const current = byID(session.id) || session;
      planFirst.checked = !!current.data?.plan || (current.data?.projects || []).length > 1;
      const fold = el("details", { open: briefOpen }, el("summary", { text: `Brief, revision ${d.revision}` }), el("div", { class: "brief" }, renderMarkdown(d.content || "")));
      fold.addEventListener("toggle", () => (briefOpen = fold.open));
      brief.replaceChildren(fold, controls, error);
      offer();
    } catch (e) {
      if (revision === null) brief.replaceChildren(el("p", { class: "hint", text: "No brief yet. Talk the work through and the designer drafts one." }));
    }
  }
  readBrief();
  const deleteError = el("p", { class: "field-error", role: "alert" });
  const head = region(() => {
    const current = byID(session.id) || session;
    const remove = iconButton("delete", "Delete design session", "danger");
    remove.addEventListener("click", async () => {
      if (busy || !(await confirmDanger(`Delete ${shortTitle(current.name)}?`, "This permanently deletes the design session, its brief and its conversation.", "Delete session"))) return;
      if (route().id !== session.id || busy) return;
      busy = true;
      offer();
      remove.disabled = true;
      try {
        await call("POST", "/transition", { subject: session.id, from: "open", to: "gone" });
        if (route().id === session.id) go({ view: "home" });
      } catch (e) {
        deleteError.textContent = e.message;
      } finally {
        busy = false;
        remove.disabled = false;
        offer();
        refresh();
      }
    });
    return el("div", { class: "view-head" }, el("h2", { text: current.name }), el("div", { class: "meta" }, statePill(current), current.state === "open" && remove), deleteError);
  }, () => JSON.stringify([byID(session.id)?.name, byID(session.id)?.state]));
  const talk = conversation({ path: `/design/${session.id}/conversation`, sendPath: `/design/${session.id}/message`, to: "designer", above: brief });
  return {
    node: el("div", { class: "view" }, el("div", { class: "overview" }, head.node), el("ftl-panel", { heading: "Conversation" }, talk.node)),
    update: () => {
      const current = byID(session.id);
      if (!current) return render(true);
      const group = current.data?.workgroup;
      if (followStartAfter !== null && reads.applied > followStartAfter && group && byID(group)) {
        return go({ view: "workgroup", id: group });
      }
      head.update();
      offer();
      readBrief();
      talk.update();
    },
  };
}

function queued() {
  const items = (board.queue || []).filter((i) => !known.left.has(i.id));
  for (const k of known.queued) if (k.read >= reads.applied && !known.left.has(k.item.id) && !items.some((i) => i.id === k.item.id)) items.push(k.item);
  return items.map((i) => (known.ready.has(i.id) && i.status !== "ready" ? { ...i, status: "ready" } : i));
}

async function moveQueued(id, gap) {
  const read = ++reads.started;
  try {
    const out = await call("POST", `/queue/${id}/move`, gap);
    if (read > reads.applied) {
      reads.applied = read;
      board = { ...board, queue: out.items || [] };
      render(false);
    }
    return "";
  } catch (e) {
    return e.message;
  } finally {
    refresh();
  }
}

function shortTitle(title) {
  const chars = [...title];
  return chars.length > 48 ? chars.slice(0, 47).join("") + "…" : title;
}

function projectNames(ids) {
  return (ids || []).map((id) => byID(id)?.name || id);
}

function shortProjects(ids) {
  const names = projectNames(ids);
  return names.length > 3 ? `${names[0]}, ${names[1]}, …` : names.join(", ");
}

function queueBadge(item) {
  return el("ftl-badge", { class: "queue-status", "data-status": item.status, variant: item.status === "ready" ? "green" : "default", text: item.status });
}

function queueList(initial) {
  let selected = initial;
  const list = el("ol", { class: "queue-list", "aria-label": "Queued designs, the front of the queue first" });
  const indicator = el("div", { class: "queue-drop", "aria-hidden": "true", hidden: true });
  const rowsBox = el("div", { class: "queue-rows" }, list, indicator);
  const notice = el("p", { class: "field-error queue-notice", role: "alert" });
  let noticeFor = "";
  let drag = null;
  let saving = false;
  let dragged = false;
  let shown = null;
  const rows = () => [...list.querySelectorAll(":scope > li")];
  const rowOf = (id) => list.querySelector(`:scope > li[data-queued="${CSS.escape(id)}"]`);
  const same = (a, b) => a.after === b.after && a.before === b.before;
  function row(item) {
    return el(
      "li",
      { "data-queued": item.id },
      el(
        "a",
        { class: "queue-row", href: link({ view: "queue", id: item.id }), draggable: "false", "aria-current": item.id === selected ? "true" : false, "aria-keyshortcuts": "Alt+ArrowUp Alt+ArrowDown", title: item.title },
        el("span", { class: "queue-title", text: shortTitle(item.title) }),
        el("span", { class: "queue-projects", text: shortProjects(item.projects) }),
        queueBadge(item),
      ),
      el("span", { class: "queue-keys", "aria-hidden": "true", text: "Alt+↑ or Alt+↓ moves it" }),
    );
  }
  function place() {
    const target = (noticeFor && rowOf(noticeFor)) || node;
    if (notice.parentNode === target) return;
    if (target === node) node.insertBefore(notice, rowsBox);
    else target.append(notice);
  }
  function reveal() {
    if (notice.textContent) (notice.parentNode === node ? notice : notice.parentNode).scrollIntoView({ block: "nearest" });
  }
  function say(id, text) {
    noticeFor = id;
    notice.textContent = text;
    place();
    reveal();
  }
  function draw() {
    const items = queued();
    const key = JSON.stringify([items, items.map((i) => projectNames(i.projects))]);
    if (key === shown) return place();
    shown = key;
    const focused = list.contains(document.activeElement) && document.activeElement.closest("li[data-queued]")?.dataset.queued;
    list.replaceChildren(...items.map(row));
    rowsBox.hidden = !items.length;
    if (focused) rowOf(focused)?.querySelector(".queue-row").focus({ preventScroll: true });
    rebind();
    place();
    reveal();
  }
  function rebind() {
    if (!drag) return;
    const next = rowOf(drag.id);
    if (!drag.active || !next) {
      const left = drag.active && drag.id;
      end();
      if (left) say("", "That design left the queue while you dragged it, so the order is unchanged.");
      return;
    }
    drag.row = next;
    next.dataset.dragging = "true";
    show();
  }
  function neighbours(id) {
    const at = rowOf(id);
    return { after: at?.previousElementSibling?.dataset.queued, before: at?.nextElementSibling?.dataset.queued };
  }
  function stands(id, gap) {
    const ids = queued().map((i) => i.id);
    const others = ids.filter((q) => q !== id);
    if (others.length === ids.length) return false;
    const at = gap.after ? others.indexOf(gap.after) + 1 : 0;
    return (!gap.after || at > 0) && others[at] === gap.before;
  }
  async function move(id, gap) {
    saving = true;
    list.setAttribute("aria-busy", "true");
    say(id, "");
    const refused = await moveQueued(id, gap);
    saving = false;
    list.removeAttribute("aria-busy");
    if (refused) say(id, refused);
  }
  function visible() {
    const box = rowsBox.getBoundingClientRect();
    const view = { top: Math.max(box.top, 0), bottom: Math.min(box.bottom, innerHeight), left: Math.max(box.left, 0), right: Math.min(box.right, innerWidth) };
    for (const r of [node.getBoundingClientRect(), main.getBoundingClientRect()]) {
      view.top = Math.max(view.top, r.top);
      view.bottom = Math.min(view.bottom, r.bottom);
      view.left = Math.max(view.left, r.left);
      view.right = Math.min(view.right, r.right);
    }
    return view;
  }
  function locate() {
    const { x, y } = drag;
    const view = visible();
    if (x < view.left || x > view.right || y < view.top || y > view.bottom) return null;
    const all = rows();
    const boxes = all.map((r) => r.getBoundingClientRect());
    let slot = boxes.findIndex((r) => y < r.top + r.height / 2);
    if (slot < 0) slot = boxes.length;
    const spacing = boxes.length > 1 ? boxes[1].top - boxes[0].bottom : 0;
    const at = slot === 0 ? boxes[0].top - spacing / 2 : slot === boxes.length ? boxes[slot - 1].bottom + spacing / 2 : (boxes[slot - 1].bottom + boxes[slot].top) / 2;
    if (at < view.top || at > view.bottom) return null;
    const ids = all.map((r) => r.dataset.queued);
    const after = ids[slot - 1] === drag.id ? ids[slot - 2] : ids[slot - 1];
    const before = ids[slot] === drag.id ? ids[slot + 1] : ids[slot];
    return { after, before, at };
  }
  function show() {
    const spot = locate();
    drag.shown = spot && { after: spot.after, before: spot.before };
    indicator.hidden = !spot;
    if (spot) indicator.style.setProperty("--drop-at", `${spot.at - rowsBox.getBoundingClientRect().top}px`);
  }
  function autoscroll() {
    const scroller = node.scrollHeight > node.clientHeight ? node : main;
    const edge = scroller.getBoundingClientRect();
    if (drag.y < edge.top + 32) scroller.scrollTop -= 8;
    else if (drag.y > edge.bottom - 32) scroller.scrollTop += 8;
  }
  function frame() {
    if (!drag?.active) return;
    if (!list.isConnected) return end();
    autoscroll();
    show();
    drag.frame = requestAnimationFrame(frame);
  }
  function begin(e) {
    drag.active = true;
    say("", "");
    list.setPointerCapture(e.pointerId);
    drag.row.dataset.dragging = "true";
    rowsBox.dataset.dragging = "true";
    drag.frame = requestAnimationFrame(frame);
  }
  function end() {
    if (!drag) return;
    window.removeEventListener("pointermove", onMove, true);
    window.removeEventListener("pointerup", onUp, true);
    window.removeEventListener("pointercancel", end, true);
    window.removeEventListener("keydown", onKey, true);
    window.removeEventListener("blur", end);
    if (drag.active) {
      cancelAnimationFrame(drag.frame);
      drag.row.removeAttribute("data-dragging");
      rowsBox.removeAttribute("data-dragging");
      indicator.hidden = true;
      if (list.hasPointerCapture(drag.pointer)) list.releasePointerCapture(drag.pointer);
      dragged = true;
      setTimeout(() => (dragged = false));
    }
    drag = null;
  }
  function onMove(e) {
    if (e.pointerId !== drag.pointer) return;
    if (!(e.buttons & 1) || !drag.row.isConnected) return end();
    if (!drag.active) {
      if (Math.abs(e.clientY - drag.startY) < 5) return;
      begin(e);
    }
    e.preventDefault();
    drag.x = e.clientX;
    drag.y = e.clientY;
    show();
  }
  function onUp(e) {
    if (e.pointerId !== drag.pointer) return;
    if (!drag.active) return end();
    drag.x = e.clientX;
    drag.y = e.clientY;
    const { id, shown: chosen } = drag;
    const spot = locate();
    end();
    if (!chosen) return;
    if (!spot || !same(spot, chosen)) return say(id, "The list moved under the pointer as you let go, so the order is unchanged. Drag the design again.");
    if (same(chosen, neighbours(id))) return;
    if (!stands(id, chosen)) return say(id, "The queue changed while you dragged, and the place shown is no longer there, so the order is unchanged. Drag the design again.");
    move(id, chosen);
  }
  function onKey(e) {
    if (e.key !== "Escape" || !drag?.active) return;
    e.preventDefault();
    end();
  }
  list.addEventListener("pointerdown", (e) => {
    end();
    const row = e.target.closest(".queue-row")?.parentElement;
    if (!row || e.button !== 0 || e.pointerType === "touch" || saving) return;
    drag = { id: row.dataset.queued, row, pointer: e.pointerId, startY: e.clientY, x: e.clientX, y: e.clientY, active: false, shown: null, frame: 0 };
    window.addEventListener("pointermove", onMove, true);
    window.addEventListener("pointerup", onUp, true);
    window.addEventListener("pointercancel", end, true);
    window.addEventListener("keydown", onKey, true);
    window.addEventListener("blur", end);
  });
  list.addEventListener("lostpointercapture", () => drag?.active && end());
  list.addEventListener("click", (e) => dragged && (e.preventDefault(), e.stopPropagation()), true);
  list.addEventListener("dragstart", (e) => e.preventDefault());
  list.addEventListener("keydown", (e) => {
    const row = e.target.closest(".queue-row")?.parentElement;
    if (!row || drag?.active || saving || !e.altKey || (e.key !== "ArrowUp" && e.key !== "ArrowDown")) return;
    e.preventDefault();
    const ids = rows().map((r) => r.dataset.queued);
    const id = row.dataset.queued;
    const to = ids.indexOf(id) + (e.key === "ArrowUp" ? -1 : 1);
    if (to < 0 || to >= ids.length) return;
    const others = ids.filter((q) => q !== id);
    move(id, { after: others[to - 1], before: others[to] });
  });
  const empty = region(() => (queued().length ? null : el("p", { class: "hint", text: "Nothing is queued. Queue a brief from a design session, and proposals the service accepts arrive here." })), () => String(queued().length > 0));
  const node = el("div", { class: "queue-side" }, rowsBox, empty.node);
  draw();
  return {
    node,
    update: () => {
      draw();
      empty.update();
    },
    select: (id) => {
      selected = id;
      say("", "");
      for (const a of list.querySelectorAll(".queue-row")) {
        if (a.parentElement.dataset.queued === id) a.setAttribute("aria-current", "true");
        else a.removeAttribute("aria-current");
      }
    },
  };
}

const redesignConsequence = "The design leaves the queue, and a new design session opens with this brief as its revision 1 and an empty conversation. Any earlier conversation and brief revisions of this design are deleted.";

function queueDetail(id) {
  const error = el("p", { class: "field-error", role: "alert" });
  const briefBox = el("div", { class: "brief queue-brief" }, el("p", { class: "hint", text: "Loading the brief…" }));
  const summary = el("div", { class: "region" });
  const node = el("section", { class: "queue-detail", "aria-label": "Selected design" }, summary, error, briefBox);
  let revision = null;
  let failedAt = -1;
  let reading = 0;
  let shown = null;
  let busy = false;
  let recheck = -1;
  let confirming = false;
  let wanted = "";
  const present = () => queued().some((i) => i.id === id);
  function focusOn(action) {
    const named = summary.querySelector(`[data-action="${action}"]`);
    const target = named && !named.hasAttribute("disabled") ? named : (named?.closest(".queue-place") || summary).querySelector(".queue-actions [variant='primary']:not([disabled]), .queue-place [data-action]:not([disabled])");
    wanted = target ? "" : action;
    if (target) focusDrawn(target);
  }
  async function readBrief() {
    const n = ++reading;
    const since = reconnects;
    const refocus = briefBox.contains(document.activeElement);
    failedAt = -1;
    briefBox.replaceChildren(el("p", { class: "hint", text: "Loading the brief…" }));
    try {
      const d = await call("GET", `/documents/${id}/brief.md`);
      if (n !== reading) return;
      revision = d.revision;
      briefBox.replaceChildren(renderMarkdown(d.content || ""));
    } catch (e) {
      if (n !== reading) return;
      failedAt = since;
      const again = el("ftl-button", { size: "sm", "data-action": "read-brief", text: "Read the brief again" });
      again.addEventListener("click", readBrief);
      briefBox.replaceChildren(failure(`${e.message} The brief is read again when the connection recovers.`), again);
      if (refocus) focusDrawn(again);
    }
    update();
  }
  function refused(text) {
    error.textContent = text;
    recheck = reads.started;
    busy = false;
    update();
    error.scrollIntoView({ block: "nearest" });
  }
  async function run(action, body) {
    if (busy || !present()) return;
    busy = true;
    error.textContent = "";
    update();
    try {
      const out = await call("POST", action === "delete" ? "/transition" : `/queue/${id}/${action}`, body);
      busy = false;
      if (action === "delete") go({ view: "queue" });
      if (action === "ready") known.ready.add(id);
      else known.left.add(id);
      if (action === "redesign") {
        known.subjects.push({ value: out, read: reads.started });
        go({ view: "design", id: out.id });
      }
      render(false);
      refresh();
      if (action === "ready") focusOn("start");
      return;
    } catch (e) {
      refused(e.message);
      await refresh();
    }
    focusOn(action);
  }
  async function reorder(action, gap) {
    if (busy || !present()) return;
    busy = true;
    error.textContent = "";
    update();
    const reason = await moveQueued(id, gap);
    if (reason) refused(reason);
    busy = false;
    update();
    focusOn(action);
  }
  async function confirmAction(item, action) {
    if (busy || confirming) return;
    confirming = true;
    const deleting = action === "delete";
    const confirmed = deleting
      ? await confirmDanger(`Delete ${shortTitle(item.title)}?`, "This removes the item from the queue and permanently deletes its brief and conversation.", "Delete item")
      : await confirmDanger(`Redesign ${shortTitle(item.title)}?`, redesignConsequence, "Redesign");
    confirming = false;
    if (confirmed && present() && node.isConnected) return run(action, deleting ? { subject: item.id, from: item.status, to: "gone" } : null);
    focusOn(action);
  }
  function close() {
    if (confirming) confirmDialog.close("cancel");
  }
  function placeIn(ids, locked) {
    const at = ids.indexOf(id);
    const others = ids.filter((q) => q !== id);
    const button = (action, text, label, to) => {
      const control = el("ftl-button", { size: "sm", variant: "ghost", "data-action": action, "aria-label": label, text, disabled: locked || to === at });
      control.addEventListener("click", () => reorder(action, { after: others[to - 1], before: others[to] }));
      return control;
    };
    return el(
      "div",
      { class: "queue-place", role: "group", "aria-label": "Place in the queue" },
      el("span", { class: "queue-at", text: `${at + 1} of ${ids.length} in the queue` }),
      button("first", "First", "Move first", 0),
      button("up", "Up", "Move up", Math.max(at - 1, 0)),
      button("down", "Down", "Move down", Math.min(at + 1, others.length)),
      button("last", "Last", "Move last", others.length),
    );
  }
  function update() {
    const items = queued();
    const item = items.find((i) => i.id === id);
    if (!item) close();
    if (item && failedAt >= 0 && failedAt !== reconnects) readBrief();
    const locked = busy || reads.applied <= recheck;
    const ids = items.map((i) => i.id);
    const key = JSON.stringify([item, item && projectNames(item.projects), item && ids, revision, items.length > 0, locked]);
    if (key === shown) return;
    shown = key;
    briefBox.hidden = !item;
    if (!item) {
      const text = id ? "This design is no longer in the queue." : items.length ? "Select a design in the queue to read its brief and act on it." : "";
      summary.replaceChildren(...(text ? [el("p", { class: "hint", text })] : []));
      return;
    }
    const lost = !document.activeElement || document.activeElement === document.body;
    const focused = (summary.contains(document.activeElement) && document.activeElement.dataset.action) || (lost && wanted);
    const back = el("ftl-button", { "data-action": "redesign", text: "Redesign", disabled: locked });
    back.addEventListener("click", () => confirmAction(item, "redesign"));
    const remove = iconButton("delete", "Delete queued item", "danger");
    remove.disabled = locked;
    remove.addEventListener("click", () => confirmAction(item, "delete"));
    const ready = item.status === "ready";
    const forward = el("ftl-button", { "data-action": ready ? "start" : "ready", variant: "primary", text: ready ? "Start" : "Mark ready", disabled: locked || (ready && revision === null) });
    forward.addEventListener("click", () => run(forward.dataset.action, ready ? { revision } : null));
    summary.replaceChildren(
      el(
        "div",
        { class: "queue-summary", "data-queued": item.id },
        el("div", { class: "queue-facts" }, el("h3", { text: item.title }), el("ul", { class: "queue-projects", "aria-label": "Projects" }, projectNames(item.projects).map((name) => el("li", { text: name }))), queueBadge(item)),
        el("div", { class: "queue-actions" }, remove, back, forward),
        placeIn(ids, locked),
      ),
    );
    if (focused) focusOn(focused);
  }
  if (id) readBrief();
  else briefBox.replaceChildren();
  update();
  return { node, update, close };
}

function queueView(r) {
  const list = queueList(r.id);
  let detail = queueDetail(r.id);
  const node = el("div", { class: "view queue-view", "data-selected": r.id ? "true" : false }, el("div", { class: "view-head" }, el("h2", { text: "Queue" })), list.node, detail.node);
  return {
    node,
    update: () => {
      list.update();
      detail.update();
    },
    reroute: (next) => {
      if (next.view !== "queue") return false;
      detail.close();
      const fresh = queueDetail(next.id);
      detail.node.replaceWith(fresh.node);
      detail = fresh;
      list.select(next.id);
      node.toggleAttribute("data-selected", !!next.id);
      main.scrollTop = 0;
      return true;
    },
    leave: () => detail.close(),
  };
}

function projectOptions(select) {
  for (const p of subjects("project")) select.append(el("option", { value: p.id, text: p.name }));
  return select;
}

function newView() {
  const projects = subjects("project");
  if (!projects.length) return { node: el("div", { class: "view" }, el("h2", { text: "New work" }), el("p", { class: "hint" }, "No project is registered yet. ", el("a", { href: link({ view: "projects" }), text: "Register a project" }), " first.")) };
  const designError = el("p", { class: "field-error", role: "alert" });
  const handError = el("p", { class: "field-error", role: "alert" });
  const designProject = projectOptions(el("select", { id: "design-project", name: "project" }));
  const design = el("ftl-button", { slot: "footer", variant: "primary", text: "Open a design session" });
  design.addEventListener("click", async () => {
    design.disabled = true;
    try {
      const session = await call("POST", "/design", { project: designProject.value });
      await refresh();
      go({ view: "design", id: session.id });
    } catch (e) {
      designError.textContent = e.message;
      design.disabled = false;
    }
  });
  const handProject = projectOptions(el("select", { id: "handin-project", name: "projects", multiple: true, size: Math.min(4, projects.length) }));
  const brief = el("ftl-input", { class: "prose-field", id: "handin-brief", name: "brief", label: "Brief", multiline: true, rows: 8, autocomplete: "off", placeholder: "What should be true when this is done…" });
  brief.value = drafts.handin || "";
  brief.addEventListener("input", () => (drafts.handin = brief.value));
  const direct = el("ftl-checkbox", { id: "handin-direct", name: "direct", text: "Build it straight from this brief, with no spec to ratify" });
  const skip = el("ftl-checkbox", { id: "handin-skip", name: "skip_debate", text: "Skip the committee's debate of the plan" });
  const hand = el("ftl-button", { slot: "footer", text: "Hand in the brief" });
  hand.addEventListener("click", async () => {
    const chosen = [...handProject.selectedOptions].map((o) => o.value);
    if (!chosen.length) {
      handError.textContent = "Choose at least one project.";
      handProject.focus();
      return;
    }
    if (!brief.value.trim()) {
      handError.textContent = "Write the brief.";
      brief.focus();
      return;
    }
    hand.disabled = true;
    try {
      const handed = await call("POST", "/handin", { key: `web-${Date.now()}`, projects: chosen, brief: brief.value, direct: direct.checked, skip_debate: skip.checked });
      delete drafts.handin;
      await refresh();
      go({ view: "workgroup", id: handed.workgroup });
    } catch (e) {
      handError.textContent = e.message;
      hand.disabled = false;
    }
  });
  return {
    node: el(
      "div",
      { class: "view" },
      el("h2", { text: "New work" }),
      el("ftl-panel", { class: "form", heading: "Talk it through first" }, el("label", {}, "Project", designProject), designError, design),
      el("ftl-panel", { class: "form", heading: "Hand in a brief" }, el("label", {}, "Projects, the first is home", handProject), brief, el("p", { class: "hint", text: "An architect drafts a spec and a plan from the brief, and you ratify them before anything is built. A brief that already says exactly what must be true can be built straight from it: one builder, one review. Work in several projects is always planned." }), direct, skip, handError, hand)
    ),
  };
}

const factoryParts = [
  ["sandbox", "Sandbox", "What holds an agent session on the service's machine. With none, a session reaches everything the service's user can."],
  ["ci", "CI", "When configured, Osmia waits for CI on the pushed commit. For planned work, the shared final reviewer gets the result. For direct work, Osmia then reuses the earlier verdict or your approval and shows the result at delivery."],
  ["delivery", "Delivery", "Pushes feature branches and opens pull requests. While it is off nothing is pushed."],
  ["web", "Web", "Where sessions search and read the web: the service's own tools, or the agent's."],
  ["jev", "Jev", "Answers decisions that have set options. With Jev off, you or the manager decide."],
  ["memory", "Memory", "What planning roles read of earlier decisions, and where yours are kept."],
  ["telemetry", "Telemetry", "Exports the history as spans."],
  ["dictation", "Dictation", "Lets you speak a message."],
  ["notify", "Notifications", "Announces a decision that waits on you."],
];

function partTone(key, value) {
  if (key === "sandbox" && value === "none") return "red";
  return value === "off" ? "default" : "green";
}

function factoryPanel() {
  const body = el("div", { class: "parts" }, el("p", { class: "hint", text: "Loading…" }));
  call("GET", "/health")
    .then((health) => {
      const parts = health.components || {};
      body.replaceChildren(...factoryParts.filter(([key]) => parts[key]).map(([key, name, about]) => el("div", { class: "part", "data-part": key }, el("span", { class: "label", text: name }), el("ftl-badge", { variant: partTone(key, parts[key]), text: parts[key] }), el("span", { class: "hint", text: about }))));
    })
    .catch((e) => body.replaceChildren(failure(`${e.message} Open this view again to read it.`)));
  return el("ftl-panel", { heading: "This factory" }, body);
}

function pair(label, value, mono) {
  return value && el("div", { class: "pair" }, el("span", { class: "label", text: label }), el("span", { class: mono ? "mono" : "", translate: mono ? "no" : false, text: value }));
}

function initiativeForm(item) {
  const project = projectOptions(el("select", { name: "project", id: "initiative-project" }));
  const name = el("ftl-input", { name: "name", label: "Name", autocomplete: "off" });
  const concern = el("ftl-input", { class: "prose-field", name: "concern", label: "Concern", multiline: true, rows: 4, placeholder: "What should this initiative look after?", autocomplete: "off" });
  const interval = el("ftl-input", { name: "interval", label: "Interval (1h to 720h)", autocomplete: "off" });
  name.value = item?.name || "";
  concern.value = item?.concern || "";
  interval.value = item?.interval || "24h";
  const inputs = ["telemetry", "issues", "reviews", "flakes"].map((input) => {
    const box = el("ftl-checkbox", { name: input, text: input });
    box.checked = item?.inputs.includes(input) || false;
    return box;
  });
  const error = el("p", { class: "field-error", role: "alert" });
  const save = el("ftl-button", { slot: "footer", variant: "primary", text: item ? "Save changes" : "Create initiative" });
  save.addEventListener("click", async () => {
    save.disabled = true;
    error.textContent = "";
    try {
      const settings = { name: name.value, concern: concern.value, interval: interval.value, inputs: inputs.filter((box) => box.checked).map((box) => box.getAttribute("name")) };
      if (item) await call("PATCH", `/initiatives/${item.id}`, settings);
      else await call("POST", "/initiatives", { project: project.value, ...settings });
      go({ view: "initiatives" });
    } catch (e) {
      error.textContent = e.message;
      save.disabled = false;
    }
  });
  return el("ftl-panel", { class: "form", heading: item ? "Edit initiative" : "New initiative" },
    item ? pair("Project", byID(item.project)?.name || item.project) : el("label", {}, "Project", project),
    name, concern, interval, el("h3", { text: "Optional inputs" }), el("div", { class: "meta" }, inputs), error, save);
}

function initiativeCard(item) {
  const error = el("p", { class: "field-error", role: "alert" });
  const remove = el("ftl-button", { size: "sm", variant: "danger", text: "Delete", "aria-label": `Delete ${item.name}` });
  remove.addEventListener("click", async () => {
    if (!(await confirmDanger(`Delete ${item.name}?`, "This stops the initiative and deletes its activity. Its proposals and suggestion history stay.", "Delete initiative"))) return;
    remove.disabled = true;
    try {
      await call("DELETE", `/initiatives/${item.id}`);
      await refresh();
    } catch (e) {
      error.textContent = e.message;
      remove.disabled = false;
    }
  });
  const target = { view: "initiatives", id: item.id };
  return el("section", { class: "workstream" }, el("ftl-panel", { heading: item.name },
    el("p", { class: "status", text: item.concern }),
    el("div", { class: "pairs" }, pair("Interval", item.interval), pair("Inputs", item.inputs.join(", ") || "None"),
      pair("Last activation", clock(item.last) || "Not yet"), pair("Next due", clock(item.next))), error,
    el("div", { class: "meta", slot: "footer" }, el("a", { href: link(target), text: "Activity", "aria-label": `Activity for ${item.name}` }),
      el("a", { href: link({ ...target, tab: "edit" }), text: "Edit", "aria-label": `Edit ${item.name}` }), remove)));
}

function initiativeFeed(item, events) {
  const groups = new Map();
  for (const event of events) {
    const id = event.body.activation;
    if (!groups.has(id)) groups.set(id, []);
    groups.get(id).push(event);
  }
  const panels = [...groups.values()].reverse().map((entries) => {
    const start = entries[0];
    const rows = entries.map(({ at, body, summary }) => {
      const what = el("span", { class: "what" });
      if (body.event === "unavailable") what.append(`${body.input}: `);
      if (body.design) what.append(el("a", { href: link({ view: "queue", id: body.design }), text: summary }));
      else what.append(summary);
      if (body.work || body.suggestion) what.append(" ", el("code", { text: body.work || body.suggestion }));
      return el("div", { class: "event" }, el("time", { class: "at", datetime: at, text: clock(at) }),
        el("span", { class: "actor", text: body.outcome || body.event }), what);
    });
    const heading = start.body.event === "started" ? `Activation ${clock(start.at)}` : `Events from ${clock(start.at)}`;
    return el("ftl-panel", { heading }, el("div", { class: "activity-log" }, rows));
  });
  const heading = el("div", { class: "view-head" }, el("h2", { text: item.name }), el("span", { class: "hint", text: byID(item.project)?.name || item.project }));
  return panels.length ? [heading, ...panels] : [heading, el("p", { class: "hint", text: "No activations yet." })];
}

function initiativesView(r) {
  const list = el("div", { class: "region" }, el("p", { class: "hint", text: "Loading initiatives…" }));
  const back = el("a", { href: link({ view: "initiatives" }), text: "All initiatives" });
  const title = el("div", { class: "view-head" }, el("h2", { text: "Initiatives" }));
  const projects = subjects("project");
  if (projects.length) title.append(el("a", { href: link({ view: "initiatives", tab: "new" }), text: "New initiative" }));
  const node = el("div", { class: "view initiatives" }, r.id || r.tab === "new" ? back : title, list);
  if (!projects.length) {
    list.replaceChildren(el("p", { class: "hint" }, el("a", { href: link({ view: "projects" }), text: "Register a project" }), " to schedule an initiative."));
    return { node };
  }
  if (r.tab === "new") {
    list.replaceChildren(initiativeForm());
    return { node };
  }
  let request = 0;
  let displayed;
  async function update() {
    const read = ++request;
    try {
      const { initiatives } = await call("GET", "/initiatives");
      const item = initiatives.find((entry) => entry.id === r.id);
      const feed = item && r.tab !== "edit" ? await call("GET", `/initiatives/${item.id}/activity`) : null;
      const currentProjects = subjects("project");
      const key = JSON.stringify([currentProjects, initiatives, feed]);
      if (read !== request || key === displayed) return;
      displayed = key;
      if (r.id && !item) list.replaceChildren(failure("This initiative does not exist."));
      else if (feed) list.replaceChildren(...initiativeFeed(item, feed.events));
      else if (item) list.replaceChildren(initiativeForm(item));
      else if (!initiatives.length) list.replaceChildren(el("p", { class: "hint", text: "Create an initiative to check a project regularly and propose designs to the queue." }));
      else {
        const rows = [];
        for (const project of currentProjects) {
          const group = initiatives.filter((entry) => entry.project === project.id);
          if (group.length) rows.push(el("h3", { text: project.name }), ...group.map(initiativeCard));
        }
        list.replaceChildren(...rows);
      }
    } catch (e) {
      if (read !== request) return;
      displayed = null;
      list.replaceChildren(failure(e.message));
    }
  }
  update();
  return { node, update: r.tab === "edit" ? null : update };
}

function projectStorage(storage) {
  if (!storage || storage.state === "managed") return pair("Storage", storage?.message);
  const repair = storage.state === "needs_repair";
  return el("div", { class: "pair" }, el("span", { class: "label", text: "Storage" }),
    el("div", {}, el("ftl-badge", { variant: repair ? "red" : "blue", text: repair ? "Needs repair" : "Upgrading" }),
      repair && el("p", { text: storage.repair }),
      repair && el("a", { href: link({ view: "home", id: storage.decision }), text: "Open repair decision" })
    )
  );
}

function hostLabel(host) {
  const sandbox = host.environment.startsWith("darwin/") ? "Seatbelt" : "Landlock";
  return host.worker + " — " + sandbox + " (" + host.environment + ")";
}

function sameHost(a, b) {
  return a.worker === b.worker && a.environment === b.environment && a.platform === b.platform && a.builder_id === b.builder_id;
}

function projectHosts(data) {
  return Object.values(board.builder_hosts || {}).filter((host) => data.builder_hosts?.some((h) => sameHost(host, h)));
}

const repositoryHosts = {
  github: {
    name: "GitHub",
    upstream: { label: "Upstream repository", placeholder: "owner/repo…", hint: "" },
    fork: { label: "Fork, when you deliver through one", placeholder: "you/repo…", hint: "" },
    ci: ["none", "dagger-cloud"],
    ciHint: "Wait for Dagger Cloud statuses on the pushed commit, or skip the wait with none.",
  },
  gitlab: {
    name: "GitLab",
    upstream: { label: "Upstream project path", placeholder: "group/subgroup/project…", hint: "The full namespace/project path, with every nested group." },
    fork: { label: "Fork project path, when you deliver through one", placeholder: "you/project…", hint: "A fork can sit in nested groups too." },
    ci: ["none", "gitlab-ci"],
    ciHint: "Wait for GitLab pipeline and commit statuses on the pushed commit, or skip the wait with none.",
  },
};

function hostOf(data) {
  return data.host || "github";
}

function projectForm(project, close) {
  const data = project?.data || {};
  const active = project && subjects("workstream").some((ws) => ws.project === project.id);
  const id = project?.id || "project";
  const field = (key, label, placeholder, value = "") => {
    const input = el("ftl-input", { id: id + "-" + key, name: key, label, placeholder, autocomplete: "off", multiline: key === "telemetry_services" });
    input.value = value;
    return input;
  };
  const name = field("name", "Name", "widgets…");
  const upstream = field("upstream", "", "", data.upstream);
  const fork = field("fork", "", "", data.fork);
  const base = field("base", "Base branch", "main…", data.base_branch);
  const telemetry = field("telemetry_services", "Telemetry services, one per line", "checkout…", data.telemetry_services?.join("\n"));
  const setting = (key, options, value) => el("select", { name: key, autocomplete: "off", "aria-describedby": id + "-" + key + "-hint" },
    options.map(([v, text]) => el("option", { value: v, text, selected: value === v, translate: "no" })));
  const host = setting("host", Object.entries(repositoryHosts).map(([v, { name }]) => [v, name]), hostOf(data));
  const ci = setting("ci", []);
  const delivery = setting("delivery", [["", "Pull request"], ["jev", "Jev"]], data.delivery);
  if (active) {
    fork.setAttribute("disabled", "");
    base.setAttribute("disabled", "");
    delivery.disabled = true;
  }
  const row = (label, control, hint) => el("div", { class: "project-setting" }, el("label", {}, label, control),
    el("p", { class: "hint", id: control.getAttribute("aria-describedby"), text: hint }));
  const ciRow = row("CI on push", ci);
  const hostState = el("div", { class: "meta host-state", role: "status" });
  async function readHostState() {
    if (host.value !== "gitlab") {
      hostState.replaceChildren();
      return;
    }
    const health = await call("GET", "/health").catch(() => null);
    if (host.value !== "gitlab") return;
    const credentialed = health?.components?.delivery?.split(", ");
    if (credentialed?.includes("gitlab")) {
      hostState.replaceChildren();
      return;
    }
    const [word, help] = credentialed
      ? ["Not configured", "GitLab needs GITLAB_TOKEN. Set it for the service, then restart the service."]
      : ["Not known", "GitLab needs GITLAB_TOKEN set for the service. The page could not read whether it is, but you can still try."];
    hostState.replaceChildren(el("ftl-badge", { variant: "yellow", text: word }), el("span", { text: help }));
  }
  function fitHost(chosen) {
    const fit = repositoryHosts[host.value];
    for (const [input, words] of [[upstream, fit.upstream], [fork, fit.fork]]) {
      for (const [key, text] of Object.entries(words)) input.setAttribute(key, text);
    }
    const names = !data.ci || fit.ci.includes(data.ci) ? fit.ci : [...fit.ci, data.ci];
    ci.replaceChildren(...names.map((name) => el("option", { value: name, text: name, translate: "no" })));
    ci.value = names.includes(chosen) ? chosen : "none";
    ciRow.querySelector(".hint").textContent = fit.ciHint;
    readHostState();
  }
  fitHost(data.ci);
  host.addEventListener("change", () => fitHost(ci.value));
  const hosts = el("div", { class: "project-setting", role: "group", "aria-label": "Builder environments" });
  let choices = [];
  let displayed;
  function updateHosts() {
    const available = Object.values(board.builder_hosts || {}).map((host) => ({
      host, online: (fleet.clients || []).some((c) => c.name === host.worker && c.identity?.builder_id === host.builder_id && c.builder_host === host.environment),
    }));
    const key = JSON.stringify(available);
    if (key === displayed) return;
    displayed = key;
    const rows = [];
    choices = available.map(({ host, online }) => {
      const prior = choices.find((c) => sameHost(c.host, host));
      const box = prior?.box || el("ftl-checkbox", { name: host.worker, text: hostLabel(host) });
      if (!prior) box.checked = data.builder_hosts?.some((h) => sameHost(h, host)) || false;
      rows.push(el("div", { class: "meta" }, box, el("span", { class: "hint", text: host.platform }),
        el("span", { class: "mono", title: host.builder_id, text: host.builder_id.slice(0, 12) }),
        !online && el("span", { class: "hint", text: "Offline" })));
      return { box, host };
    });
    hosts.replaceChildren(el("span", { class: "label", text: "Builder environments" }),
      el("span", { class: "hint", text: "Default: " + (board.sandbox || "configured sandbox") + ". " + (choices.length ? "Selected hosts allow native builders without SBX network isolation or Dagger forwarding." : "No native environments advertised.") }),
      ...rows);
  }
  updateHosts();
  const error = el("p", { class: "field-error", role: "alert" });
  const cancel = project && iconButton("cancel", "Cancel editing " + project.name, "ghost");
  const save = project ? iconButton("save", "Save " + project.name, "primary") : el("ftl-button", { slot: "footer", variant: "primary", text: "Register project" });
  if (project) {
    save.slot = cancel.slot = "actions";
    cancel.addEventListener("click", () => close(project));
  }
  save.addEventListener("click", async () => {
    if (save.disabled) return;
    save.disabled = true;
    if (cancel) cancel.disabled = true;
    else save.textContent = "Registering…";
    error.textContent = "";
    const settings = {
      ci: ci.value,
      telemetry_services: telemetry.value.split("\n").map((v) => v.trim()).filter(Boolean),
      builder_hosts: choices.filter(({ box }) => box.checked).map(({ host }) => host),
    };
    try {
      if (!active) {
        settings.fork = fork.value.trim();
        settings.base_branch = base.value.trim() || "main";
        settings.delivery = delivery.value;
      }
      if (project) {
        const saved = await call("PATCH", "/projects/" + id, { ...settings, if_updated: project.updated });
        close(saved);
      } else {
        await call("POST", "/projects", { name: name.value.trim(), host: host.value, upstream: upstream.value.trim(), ...settings });
        for (const input of [name, upstream, fork, base, telemetry]) input.value = "";
        host.selectedIndex = delivery.selectedIndex = 0;
        fitHost();
        for (const { box } of choices) box.checked = false;
      }
      await refresh();
    } catch (e) {
      error.textContent = e.message;
      readHostState();
    } finally {
      if (cancel) cancel.disabled = false;
      else save.textContent = "Register project";
      save.disabled = false;
    }
  });
  const node = el("ftl-panel", { class: "form", heading: project?.name || "Register a project", variant: "sunken" },
    project
      ? [el("div", { class: "pairs" }, pair("Identifier", id, true), pair("Repository host", repositoryHosts[host.value].name), pair("Upstream", data.upstream, true)), hostState]
      : [name, row("Repository host", host, "Where the repository lives. This cannot change after registration."), hostState, upstream],
    active && el("p", { class: "hint", text: "Finish active work before changing the fork, base branch or delivery." }),
    fork, base, ciRow,
    row("Delivery", delivery, "Jev may land on the base branch without a fork. Forks always use pull requests."),
    hosts, telemetry, error, cancel, save);
  return { node, updateHosts };
}

function projectsView() {
  const cards = new Map();
  const editing = new Map();
  const registration = projectForm();
  const list = el("div", { class: "region" });
  const empty = el("p", { class: "hint", text: "No project is registered yet. Register one below." });
  function show(section, p, focus) {
    const edit = iconButton("edit", "Edit " + p.name);
    edit.slot = "actions";
    editing.delete(p.id);
    section.dataset.updated = JSON.stringify([p.updated, projectHosts(p.data)]);
    edit.addEventListener("click", () => {
      const form = projectForm(p, (saved) => show(section, saved === p ? byID(p.id) || p : saved, true));
      editing.set(p.id, form);
      section.replaceChildren(form.node);
      focusDrawn(form.node.querySelector("ftl-input:not([disabled]), select"));
    });
    section.replaceChildren(el("ftl-panel", { heading: p.name }, edit, el("div", { class: "pairs" },
      projectStorage(p.data.storage), pair("Identifier", p.id, true), pair("Repository host", repositoryHosts[hostOf(p.data)].name), pair("Upstream", p.data.upstream, true), pair("Fork", p.data.fork, true), pair("Base branch", p.data.base_branch, true),
      pair("Delivery", p.data.delivery === "jev" && !p.data.fork ? "Jev may land on the base branch" : "pull request"),
      pair("CI on push", p.data.ci === "none" ? "none (no wait for CI)" : p.data.ci),
      pair("Builder environments", [board.sandbox || "Default sandbox", ...projectHosts(p.data).map(hostLabel)].join(", ")),
      pair("Telemetry services", p.data.telemetry_services?.join(", ") || "none", true)
    )));
    if (focus) focusDrawn(edit);
  }
  function update() {
    registration.updateHosts();
    const projects = subjects("project");
    if (!projects.length) list.replaceChildren(empty);
    else empty.remove();
    for (const p of projects) {
      let section = cards.get(p.id);
      if (!section) {
        section = el("section", { class: "workstream" });
        cards.set(p.id, section);
        list.append(section);
      } else if (editing.has(p.id)) {
        editing.get(p.id).updateHosts();
        continue;
      } else if (section.dataset.updated === JSON.stringify([p.updated, projectHosts(p.data)])) continue;
      show(section, p);
    }
  }
  update();
  return { node: el("div", { class: "view" }, el("h2", { text: "Projects" }), list, registration.node, factoryPanel()), update };
}

function queueCounts() {
  const counts = { proposed: 0, ready: 0 };
  for (const item of queued()) counts[item.status]++;
  const visible = Object.entries(counts).filter(([, count]) => count);
  const row = document.querySelector('#sidebar [data-view="queue"]');
  row.querySelector(".queue-counts").replaceChildren(...visible.map(([status, count]) => el("span", { "data-status": status, text: count })));
  const words = visible.map(([status, count]) => `${count} ${status}`).join(", ");
  row.title = words;
  row.setAttribute("aria-label", words ? `Queue: ${words}` : "Queue");
}

function sidebar() {
  const r = route();
  const needs = ownerDecisions().length;
  const count = document.getElementById("needs-count");
  count.hidden = !needs;
  count.textContent = needs;
  queueCounts();
  const members = Map.groupBy(
    board.subjects.filter((s) => s.kind === "workstream" && s.state !== "gone"),
    (s) => s.workgroup,
  );
  const row = (subject, view) => {
    const waiting = ownerDecisions(subject.id).length;
    const delivered = view === "workgroup" && members.get(subject.id)?.every((s) => s.state === "delivered");
    const [name, icon, word] = delivered && !waiting ? tones.delivered : tone(subject);
    const href = link({ view, id: subject.id, tab: view === "workgroup" && waiting ? "conversation" : "" });
    return el("a", { class: "row", href, "aria-current": r.id === subject.id ? "page" : false, "data-tone": name, title: word }, el("ftl-icon", { class: "glyph", name: icon }), el("span", { class: "title", text: subject.name }), waiting ? el("ftl-badge", { class: "count", variant: "accent", solid: true }, String(waiting), el("span", { class: "sr", text: " decisions wait on you" })) : el("span"));
  };
  document.getElementById("workgroups").replaceChildren(...subjects("workgroup").map((g) => row(g, "workgroup")));
  document.getElementById("designs").replaceChildren(...subjects("design").filter((s) => s.state === "open").map((s) => row(s, "design")));
  for (const fixed of document.querySelectorAll("#sidebar [data-view]")) fixed.setAttribute("aria-current", r.view === fixed.dataset.view ? "page" : "false");
}

const views = { home, workgroup: workgroupView, design: designView, queue: queueView, initiatives: initiativesView, new: newView, projects: projectsView };
let shown = { key: "", update: null };

function render(force) {
  const r = route();
  sidebar();
  running();
  const pause = document.getElementById("pause-button");
  pause.textContent = board.paused ? "Resume" : "Pause";
  pause.variant = board.paused ? "primary" : "default";
  pause.pulse = !!board.paused;
  const key = JSON.stringify(r);
  if (!force && key === shown.key) {
    shown.update?.();
    return;
  }
  if (!force && shown.reroute?.(r)) {
    shown.key = key;
    shown.update?.();
    return;
  }
  shown.leave?.();
  const view = (views[r.view] || home)(r);
  shown = { key, update: view.update, reroute: view.reroute, leave: view.leave };
  main.replaceChildren(view.node);
  main.scrollTop = 0;
}

const runningButton = document.getElementById("running-button");
const runningPanel = document.getElementById("running-panel");
const unsandboxed = document.getElementById("unsandboxed");
const minutes = new Intl.NumberFormat([], { style: "unit", unit: "minute", unitDisplay: "short" });

function elapsed(started) {
  return started ? minutes.format(Math.max(0, Math.round((Date.now() - new Date(started)) / 60000))) : "";
}

function workOf(item) {
  const subject = byID(item.subject);
  const project = byID(item.project);
  const where = project && subject?.kind !== "design" ? project.name : "";
  if (subject?.kind === "unit") return { name: subject.name, where, href: link({ view: "workgroup", id: subject.workgroup, tab: "activity", unit: subject.name }) };
  if (subject?.kind === "design") return { name: subject.name, where, href: link({ view: "design", id: subject.id }) };
  const group = byID(item.workgroup);
  return { name: (group || subject)?.name || item.subject, where, href: group ? link({ view: "workgroup", id: group.id }) : "" };
}

function running() {
  const sessions = board.turns.filter((t) => t.state === "running");
  const checks = board.operations.filter((o) => o.state === "running" && o.action.endsWith("checks") && !o.action.startsWith("watch-"));
  const limit = Math.max(fleet.limit ?? (fleet.clients || []).reduce((sum, c) => sum + c.slots, 0), sessions.length);
  runningButton.replaceChildren(
    el(
      "span",
      { class: "running-strip" },
      el("span", { class: "running-label", text: "Sessions" }),
      el("ftl-bar", { class: "running-meter", color: "blue", value: sessions.length, max: Math.max(limit, 1), "aria-hidden": "true" }),
      el("span", { class: "running-of", text: `${sessions.length} of ${limit}` }),
      el("ftl-badge", { class: "running-total", variant: sessions.length ? "blue" : "default" }, el("ftl-icon", { name: "crew", "aria-hidden": "true" }), String(sessions.length)),
    ),
  );
  runningButton.setAttribute("aria-label", `${sessions.length} of ${limit} sessions running. Show what is running.`);
  const open = (fleet.clients || []).filter((c) => c.sandbox === "none" && c.slots > 0).map((c) => (c.name === "local" ? "the service's machine" : c.name));
  unsandboxed.hidden = !open.length;
  document.body.dataset.sandbox = open.length ? "none" : "held";
  unsandboxed.title = open.length ? `Sessions on ${open.join(" and ")} run with no sandbox. An agent there reaches every file, credential and network the service's user can.` : "";
  const row = (item, role) => {
    const work = workOf(item);
    return el(
      "li",
      { class: "running-row" },
      el("span", { class: "unit-state", text: role }),
      work.href ? el("a", { class: "running-work", href: work.href, text: work.name }) : el("span", { class: "running-work", text: work.name }),
      el("span", { class: "running-meta" }, work.where && el("span", { text: work.where }), el("span", { text: elapsed(item.started) }), item.client && item.client !== "local" && el("span", { text: `on ${item.client}` })),
    );
  };
  const rows = [...sessions.map((t) => row(t, t.type === "check-unit" ? "checks" : t.role)), ...checks.map((o) => row(o, "checks"))];
  const machines = (fleet.clients || []).filter((c) => c.name !== "local" || fleet.clients.length > 1);
  runningPanel.replaceChildren(
    el(
      "ftl-panel",
      { heading: "Running" },
      rows.length ? el("ul", { class: "running-list" }, rows) : el("p", { class: "hint", text: board.paused ? "The factory is paused, so nothing starts." : "Nothing is running. Sessions start when work needs them." }),
      machines.length > 0 && el("ul", { class: "running-machines", "aria-label": "Machines" }, machines.map((c) => el("li", {}, el("span", { class: "unit-state", text: c.name }), el("span", { class: "progress-detail", text: `${c.running} of ${c.slots} slots` }), el("span", { class: c.sandbox === "none" ? "progress-detail unsandboxed" : "progress-detail", text: c.sandbox === "none" ? "no sandbox" : `sandbox ${c.sandbox}` })))),
    ),
  );
}

runningButton.addEventListener("click", () => runningPanel.togglePopover());
runningPanel.addEventListener("toggle", (e) => runningButton.setAttribute("aria-expanded", String(e.newState === "open")));
runningPanel.addEventListener("click", (e) => e.target.closest("a") && runningPanel.hidePopover());

const connection = document.getElementById("connection");
const connectionState = document.getElementById("connection-state");
const connectionLabel = document.getElementById("connection-label");

const reads = { started: 0, applied: 0 };
let reconnects = 0;

async function refresh() {
  const read = ++reads.started;
  try {
    const [next, clients] = await Promise.all([call("GET", "/board"), call("GET", "/clients").catch(() => fleet)]);
    if (read < reads.applied) return;
    reads.applied = read;
    [board, fleet] = [next, clients];
    boardTick++;
    known.queued = known.queued.filter((k) => k.read >= read);
    known.subjects = known.subjects.filter((k) => k.read >= read);
    if (document.body.dataset.connection !== "live") reconnects++;
    document.body.dataset.connection = "live";
    connectionState.variant = "green";
    connectionState.textContent = "Live";
    connectionLabel.textContent = "";
    connection.title = `Live. The board is as of ${clock(board.as_of)}.`;
    render(false);
  } catch (e) {
    if (read > reads.applied) lost();
  }
}

function lost() {
  document.body.dataset.connection = "lost";
  connectionState.variant = "red";
  connectionState.textContent = "Lost";
  connection.title = "";
  connectionLabel.textContent = board.as_of ? `Showing the board from ${clock(board.as_of)}.` : "Retrying…";
}

function follow() {
  const events = new EventSource(api + "/events");
  events.addEventListener("board", refresh);
  events.onerror = lost;
}

document.querySelector(".skip").addEventListener("click", (e) => {
  e.preventDefault();
  main.focus();
});
document.getElementById("menu-button").addEventListener("click", () => {
  document.body.dataset.menu = document.body.dataset.menu === "open" ? "closed" : "open";
});
document.getElementById("pause-button").addEventListener("click", async () => {
  const error = document.getElementById("bar-error");
  error.textContent = "";
  try {
    await call(board.paused ? "DELETE" : "PUT", "/pause");
  } catch (e) {
    error.textContent = e.message;
  }
});
window.addEventListener("hashchange", () => {
  document.body.dataset.menu = "closed";
  render(false);
  main.focus({ preventScroll: true });
});
window.addEventListener("beforeunload", (e) => {
  if (Object.values(drafts).some((text) => text && text.trim()) || [...answerDrafts.values()].some((draft) => draft.text.trim())) e.preventDefault();
});
customElements.whenDefined("ftl-dialog").then(() => refresh().then(follow));
setInterval(refresh, 15000);
