"use strict";

const api = "/v1";
const main = document.getElementById("main");
let board = { as_of: "", subjects: [], decisions: [], turns: [], operations: [] };
let drafts = {};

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
  return { view: params.get("view") || "home", id: params.get("id") || "", tab: params.get("tab") || "conversation", unit: params.get("unit") || "", entry: params.get("entry") || "" };
}

function link(next) {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(next)) if (value) params.set(key, value);
  return "#" + params.toString();
}

function go(next) {
  location.hash = link(next);
}

function subjects(kind) {
  return board.subjects.filter((s) => s.kind === kind);
}

function byID(id) {
  return board.subjects.find((s) => s.id === id);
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
  return node.contains(active) && ["TEXTAREA", "INPUT", "SELECT"].includes(active.tagName);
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

const tones = {
  handed: ["live", "●", "drafting"],
  sketched: ["live", "●", "sketched"],
  "in-shed": ["live", "●", "in debate"],
  ratified: ["live", "●", "sealing"],
  building: ["live", "●", "building"],
  assembled: ["live", "●", "in final review"],
  delivered: ["waiting", "◐", "pull request open"],
  open: ["waiting", "◐", "open"],
  started: ["live", "●", "started"],
};

function needsOwner(subject) {
  return ownerDecisions().some((d) => d.subject === subject.id || (subject.kind === "workstream" && d.workstream === subject.id) || (subject.kind === "workgroup" && d.workgroup === subject.id));
}

function tone(subject) {
  if (needsOwner(subject)) return ["needs", "◆", "needs you"];
  return tones[subject.state] || ["", "○", subject.state];
}

function statePill(subject) {
  const [name, glyph, word] = tone(subject);
  return el("span", { class: "state", "data-tone": name }, el("span", { "aria-hidden": "true", text: glyph }), word);
}

function confirmDanger(title, consequence, action) {
  const dialog = document.getElementById("confirm");
  document.getElementById("confirm-title").textContent = title;
  document.getElementById("confirm-consequence").textContent = consequence;
  document.getElementById("confirm-action").textContent = action;
  dialog.returnValue = "";
  dialog.showModal();
  return new Promise((resolve) => dialog.addEventListener("close", () => resolve(dialog.returnValue === "confirm"), { once: true }));
}

const abandonConsequence = "The workstream and everything the factory recorded for it are deleted. Your branch and pull request are left as they are.";

function decisionCard(d) {
  const subject = byID(d.subject);
  const error = el("p", { class: "field-error", role: "alert" });
  const note = el("textarea", { name: "answer", "aria-label": "Your words", placeholder: "Write your answer or note…", autocomplete: "off", hidden: true });
  note.value = drafts[d.id] || "";
  note.hidden = !note.value;
  note.addEventListener("input", () => (drafts[d.id] = note.value));
  const choices = el("div", { class: "choices" });
  for (const o of d.options || []) {
    const destroys = o.move === "gone" || o.name === "abandon";
    const button = el("button", { type: "button", class: destroys ? "danger" : o.name === d.recommended ? "primary" : "", "data-option": o.name, text: o.label });
    button.addEventListener("click", async () => {
      if (o.text && note.hidden) {
        note.hidden = false;
        note.focus();
        return;
      }
      if (o.text && !note.value.trim()) {
        error.textContent = "Write the text this option carries, then choose it again.";
        note.focus();
        return;
      }
      if (destroys && !(await confirmDanger("Abandon this work?", abandonConsequence, "Abandon"))) return;
      button.disabled = true;
      try {
        await call("POST", `/decisions/${d.id}/answer`, { option: o.name, text: note.value.trim() });
        delete drafts[d.id];
      } catch (e) {
        error.textContent = e.message;
        button.disabled = false;
      }
    });
    choices.append(button);
  }
  const passed = (d.passed || []).map((p) => el("div", { class: "pair" }, el("span", { class: "label", text: p.by === "jev" ? "Passed by Jev" : `Passed by the ${p.by}` }), el("span", { text: p.why })));
  return el(
    "article",
    { class: "decision", "data-kind": d.kind, "data-decision": d.id },
    el("p", { class: "question", text: d.question }),
    d.detail && el("div", { class: "detail" }, renderMarkdown(d.detail)),
    d.recommendation && el("div", { class: "recommendation" }, renderMarkdown(d.recommendation)),
    note,
    choices,
    error,
    el(
      "details",
      { class: "footnote" },
      el("summary", { text: "How this reached you" }),
      passed,
      subject && el("div", { class: "pair" }, el("span", { class: "label", text: `About the ${subject.kind}` }), el("span", { text: subject.name })),
      el("div", { class: "pair" }, el("span", { class: "label", text: "Decision" }), el("span", { class: "mono", translate: "no", text: d.id }))
    )
  );
}

function decisionsRegion(scope) {
  return region(
    () => {
      const waiting = ownerDecisions(scope);
      return waiting.length ? el("div", { class: "decisions" }, waiting.map(decisionCard)) : null;
    },
    () => JSON.stringify(ownerDecisions(scope))
  );
}

function tube(workstream, selected) {
  const units = board.subjects.filter((s) => s.kind === "unit" && s.workstream === workstream.id);
  if (!units.length) return null;
  const readout = el("p", { class: "tube-readout", "aria-live": "polite" });
  const pending = board.subjects.filter((s) => s.kind === "edge" && s.workstream === workstream.id && s.state === "waiting").map((s) => s.data?.project);
  const cells = units.map((u) => {
    const needs = board.decisions.some((d) => d.subject === u.id);
    const awaited = u.state === "planned" ? (u.data?.after || []).filter((p) => pending.includes(p)) : [];
    const label = `${u.name}: ${needs ? "waits on a decision" : awaited.length ? `waits for ${awaited.join(" and ")} to merge` : u.state}`;
    const cell = el("a", { class: "cell", href: link({ ...route(), tab: "activity", unit: u.name, entry: "" }), "data-state": u.state, "data-needs": needs ? "true" : false, "aria-label": label, title: label, "aria-current": selected === u.name ? "true" : false });
    cell.addEventListener("mouseenter", () => (readout.textContent = label));
    cell.addEventListener("focus", () => (readout.textContent = label));
    return cell;
  });
  return el("div", {}, el("div", { class: "nest-tube", role: "group", "aria-label": "Units" }, cells), readout);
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

function workstreamBlock(ws, selectedUnit) {
  const pr = ws.data?.pull_request;
  const error = el("p", { class: "field-error", role: "alert" });
  const abandon = el("button", { type: "button", class: "danger", text: "Abandon" });
  abandon.addEventListener("click", async () => {
    if (!(await confirmDanger(`Abandon ${ws.name}?`, abandonConsequence, "Abandon"))) return;
    try {
      await call("POST", "/transition", { subject: ws.id, to: "gone", note: "abandoned by the owner" });
    } catch (e) {
      error.textContent = e.message;
    }
  });
  const project = byID(ws.project);
  return el(
    "section",
    { class: "workstream", "data-workstream": ws.id },
    el("div", { class: "workstream-head" }, el("h3", { text: project ? project.name : ws.name }), statePill(ws), el("span", { class: "hint", text: waitsOn(ws) })),
    ws.data?.status && el("p", { text: ws.data.status }),
    tube(ws, selectedUnit),
    el("div", { class: "meta" }, pr && el("a", { href: pr.url, rel: "noopener noreferrer", target: "_blank", text: `Pull request ${pr.number}${pr.ready ? "" : " (draft)"}` }), el("span", { class: "mono", translate: "no", text: ws.id }), abandon),
    error
  );
}

let dictation = false;
call("GET", "/health").then((h) => (dictation = !!h.dictation)).catch(() => {});

function dictate(input, error) {
  if (!dictation || !navigator.mediaDevices || !window.MediaRecorder) return null;
  const button = el("button", { type: "button", class: "quiet", "aria-pressed": "false", text: "Dictate" });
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
        button.setAttribute("aria-pressed", "false");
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
      button.setAttribute("aria-pressed", "true");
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

function conversation({ path, sendPath, to, milestones, above }) {
  const thread = el("div", { class: "thread", "aria-live": "polite" }, el("p", { class: "hint", text: "Loading…" }));
  const input = el("textarea", { name: "message", "aria-label": `Message to the ${to}`, placeholder: `Write to the ${to}…`, autocomplete: "off" });
  input.value = drafts[sendPath] || "";
  input.addEventListener("input", () => (drafts[sendPath] = input.value));
  const error = el("p", { class: "field-error", role: "alert" });
  const send = el("button", { type: "button", class: "primary", text: "Send" });
  let shown = null;
  async function update() {
    try {
      const [data, marks] = await Promise.all([call("GET", path), milestones ? milestones().catch(() => []) : []]);
      const key = JSON.stringify([data.messages, marks.map((m) => m.seq)]);
      if (key === shown) return;
      const follow = shown === null || atLatest();
      shown = key;
      const entries = [
        ...data.messages.map((m) => ({
          at: m.at,
          node: el("div", { class: "entry", "data-from": m.from }, el("div", { class: "who" }, el("span", { text: m.from }), el("span", { text: clock(m.at) }), (m.state === "queued" || m.state === "running") && el("span", { text: "not read yet" })), el("div", { class: "text" }, renderMarkdown(m.text || ""))),
        })),
        ...marks.map((m) => ({ at: m.at, node: el("a", { class: "milestone", href: m.href }, el("span", { text: m.text }), el("span", { text: clock(m.at) })) })),
      ].sort((a, b) => new Date(a.at) - new Date(b.at));
      thread.replaceChildren(...(entries.length ? entries.map((e) => e.node) : [el("p", { class: "hint", text: `Nothing has been said yet. Write to the ${to} to start.` })]));
      if (follow) main.scrollTop = main.scrollHeight;
    } catch (e) {
      thread.replaceChildren(el("p", { class: "field-error", text: `${e.message} The conversation is read again when the board changes.` }));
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
      main.scrollTop = main.scrollHeight;
    } catch (e) {
      error.textContent = e.message;
    }
    send.disabled = false;
  }
  send.addEventListener("click", submit);
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) submit();
  });
  update();
  return { node: el("div", { class: "conversation" }, thread, above, el("div", { class: "composer" }, input, el("div", { class: "form-actions" }, dictate(input, error), send)), error), update };
}

const folded = new Set(["turn", "operation", "check"]);

function activity(members, unit, entry) {
  const unitSubject = unit && board.subjects.find((s) => s.kind === "unit" && s.name === unit && members.some((m) => m.id === s.workstream));
  const logs = members.map((m) => {
    const log = el("div", { class: "activity-log" }, el("p", { class: "hint", text: "Loading…" }));
    const more = el("button", { type: "button", class: "quiet", text: "Load more", hidden: true });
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
        const row = el("div", { class: "event", id: `entry-${e.seq}`, "data-seq": String(e.seq), "data-current": String(e.seq) === entry ? "true" : false }, el("span", { class: "at", text: clock(e.at) }), el("span", { text: e.actor || e.kind }), el("span", { class: "what", text: e.summary }));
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
        log.replaceChildren(el("p", { class: "field-error", text: `${e.message} Reload the page to read the activity again.` }));
      }
      loading = false;
    }
    more.addEventListener("click", load);
    const ready = load().then(async () => {
      for (let pages = 0; entry && !more.hidden && !events.some((e) => String(e.seq) === entry) && pages < 20; pages++) await load();
    });
    const project = byID(m.project);
    return { node: el("section", { class: "member-activity" }, members.length > 1 && el("h3", { text: project ? project.name : m.name }), log, more), ready, update: () => more.hidden && load() };
  });
  const showing = unit && el("p", { class: "hint" }, `Showing unit ${unit}. `, el("a", { href: link({ ...route(), unit: "", entry: "" }), text: "Show everything" }));
  if (entry) Promise.all(logs.map((l) => l.ready)).then(() => document.getElementById(`entry-${entry}`)?.scrollIntoView({ block: "center" }));
  return { node: el("div", { class: "activity" }, showing, logs.map((l) => l.node)), update: () => logs.forEach((l) => l.update()) };
}

function home() {
  const decisions = decisionsRegion("");
  const empty = region(() => (ownerDecisions().length ? null : el("p", { class: "hint", text: "Nothing waits on you. A decision that is yours to make appears here." })));
  return { node: el("div", { class: "view" }, el("div", { class: "view-head" }, el("h2", { text: "Needs you" })), decisions.node, empty.node), update: () => (decisions.update(), empty.update()) };
}

function gone(id, text) {
  return { node: el("div", { class: "view" }, el("p", { class: "hint", text })), update: () => byID(id) && render(true) };
}

function workgroupView(r) {
  const group = byID(r.id);
  if (!group) return gone(r.id, "This work is finished and has been deleted.");
  const members = () => board.subjects.filter((s) => s.kind === "workstream" && s.workgroup === group.id);
  const head = region(() => {
    const current = byID(group.id) || group;
    return el("div", { class: "view-head" }, el("h2", { text: current.name }), el("div", { class: "meta" }, statePill(current), el("span", { class: "mono", translate: "no", text: current.id })));
  });
  const blocks = region(
    () => members().map((m) => workstreamBlock(m, r.unit)),
    () => JSON.stringify([members(), board.subjects.filter((s) => s.kind === "unit" && s.workgroup === group.id).map((u) => [u.id, u.state]), board.decisions.map((d) => [d.id, d.answerer]), board.turns.map((t) => [t.id, t.state]), board.operations.map((o) => [o.id, o.state])])
  );
  const decisions = decisionsRegion(group.id);
  const tab = (name, label) => el("a", { href: link({ ...r, tab: name, unit: "", entry: "" }), "aria-current": r.tab === name ? "page" : false, text: label });
  const tabs = el("nav", { class: "tabs", "aria-label": "Views of this work" }, tab("conversation", "Conversation"), tab("activity", "Activity"));
  const milestones = async () => {
    const data = await call("GET", `/history/${group.id}?kind=transition&limit=200`);
    return data.events
      .filter((e) => e.body?.subject_kind === "workstream" && e.body.from)
      .map((e) => {
        const project = byID(e.project);
        const word = (tones[e.body.to] || ["", "", e.body.to === "gone" ? "finished" : e.body.to])[2];
        return { seq: e.seq, at: e.at, text: `${project ? project.name : "The workstream"}: ${word}`, href: link({ ...r, tab: "activity", unit: "", entry: String(e.seq) }) };
      });
  };
  const body = r.tab === "activity" ? activity(members(), r.unit, r.entry) : conversation({ path: `/workgroups/${group.id}/conversation`, sendPath: `/workgroups/${group.id}/message`, to: "manager", milestones, above: decisions.node });
  return {
    node: el("div", { class: "view" }, el("div", { class: "overview" }, head.node, blocks.node, tabs), r.tab === "activity" && decisions.node, body.node),
    update: () => {
      if (!byID(group.id)) return render(true);
      head.update();
      blocks.update();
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
  let revision = null;
  async function readBrief() {
    if (typingIn(brief)) return;
    try {
      const d = await call("GET", `/documents/${session.id}/brief.md`);
      if (d.revision === revision) return;
      revision = d.revision;
      const start = el("button", { type: "button", class: "primary", text: "Start this work", disabled: (byID(session.id) || session).state !== "open" });
      start.addEventListener("click", async () => {
        start.disabled = true;
        try {
          await call("POST", `/design/${session.id}/start`, { revision: d.revision });
        } catch (e) {
          error.textContent = e.message;
          start.disabled = false;
        }
      });
      brief.replaceChildren(el("details", {}, el("summary", { text: `Brief, revision ${d.revision}` }), el("div", { class: "brief" }, renderMarkdown(d.content || ""))), start, error);
    } catch (e) {
      if (revision === null) brief.replaceChildren(el("p", { class: "hint", text: "No brief yet. Talk the work through and the designer drafts one." }));
    }
  }
  readBrief();
  const head = region(() => {
    const current = byID(session.id) || session;
    return el("div", { class: "view-head" }, el("h2", { text: current.name }), el("div", { class: "meta" }, statePill(current)));
  });
  const talk = conversation({ path: `/design/${session.id}/conversation`, sendPath: `/design/${session.id}/message`, to: "designer", above: brief });
  return {
    node: el("div", { class: "view" }, el("div", { class: "overview" }, head.node), talk.node),
    update: () => {
      if (!byID(session.id)) return render(true);
      head.update();
      readBrief();
      talk.update();
    },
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
  const design = el("button", { type: "button", class: "primary", text: "Open a design session" });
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
  const brief = el("textarea", { id: "handin-brief", name: "brief", rows: 8, autocomplete: "off", placeholder: "What should be true when this is done…" });
  brief.value = drafts.handin || "";
  brief.addEventListener("input", () => (drafts.handin = brief.value));
  const skip = el("input", { type: "checkbox", id: "handin-skip", name: "skip_debate" });
  const hand = el("button", { type: "button", text: "Hand in the brief" });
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
      const handed = await call("POST", "/handin", { key: `web-${Date.now()}`, projects: chosen, brief: brief.value, skip_debate: skip.checked });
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
      el("div", { class: "form" }, el("h3", { text: "Talk it through first" }), el("label", {}, "Project", designProject), el("div", { class: "form-actions" }, design), designError),
      el("div", { class: "form" }, el("h3", { text: "Or hand in a brief you already have" }), el("label", {}, "Projects, the first is home", handProject), el("label", {}, "Brief", brief), el("label", { class: "check" }, skip, "Skip debate"), el("div", { class: "form-actions" }, hand), handError)
    ),
  };
}

function projectsView() {
  const error = el("p", { class: "field-error", role: "alert" });
  const field = (id, label, hint) => {
    const input = el("input", { type: "text", id, name: id, placeholder: hint, autocomplete: "off", spellcheck: "false" });
    return [el("label", {}, label, input), input];
  };
  const [nameLabel, name] = field("project-name", "Name", "widgets…");
  const [upstreamLabel, upstream] = field("project-upstream", "Upstream repository", "owner/repo…");
  const [forkLabel, fork] = field("project-fork", "Fork, when you deliver through one", "you/repo…");
  const [cloneLabel, clone] = field("project-clone", "Clone on the service's machine", "/home/you/src/repo…");
  const [baseLabel, base] = field("project-base", "Base branch", "main…");
  const add = el("button", { type: "button", class: "primary", text: "Register project" });
  add.addEventListener("click", async () => {
    add.disabled = true;
    error.textContent = "";
    try {
      await call("POST", "/projects", { name: name.value.trim(), upstream: upstream.value.trim(), fork: fork.value.trim(), clone: clone.value.trim(), base_branch: base.value.trim() || "main" });
      for (const input of [name, upstream, fork, clone, base]) input.value = "";
    } catch (e) {
      error.textContent = e.message;
    }
    add.disabled = false;
  });
  const pair = (label, value, mono) => value && el("div", { class: "pair" }, el("span", { class: "label", text: label }), el("span", { class: mono ? "mono" : "", translate: mono ? "no" : false, text: value }));
  const list = region(
    () => {
      const projects = subjects("project");
      if (!projects.length) return el("p", { class: "hint", text: "No project is registered yet. Register one below." });
      return projects.map((p) =>
        el("section", { class: "workstream" }, el("h3", { text: p.name }), el("div", { class: "pairs" }, pair("Identifier", p.id, true), pair("Upstream", p.data.upstream, true), pair("Fork", p.data.fork, true), pair("Clone", p.data.clone, true), pair("Base branch", p.data.base_branch, true), pair("Delivery", p.data.delivery === "jev" ? "may land on the base branch" : "pull request"), p.data.flake_fixes && pair("Flake fixes", "on")))
      );
    },
    () => JSON.stringify(subjects("project"))
  );
  return { node: el("div", { class: "view" }, el("h2", { text: "Projects" }), list.node, el("div", { class: "form" }, el("h3", { text: "Register a project" }), nameLabel, upstreamLabel, forkLabel, cloneLabel, baseLabel, el("div", { class: "form-actions" }, add), error)), update: list.update };
}

function sidebar() {
  const r = route();
  const needs = ownerDecisions().length;
  const count = document.getElementById("needs-count");
  count.hidden = !needs;
  count.textContent = needs;
  const row = (subject, view) => {
    const waiting = ownerDecisions(subject.id).length;
    const [name, glyph, word] = tone(subject);
    return el("a", { class: "row", href: link({ view, id: subject.id }), "aria-current": r.id === subject.id ? "page" : false, "data-tone": name, title: word }, el("span", { class: "glyph", "aria-hidden": "true", text: glyph }), el("span", { class: "title", text: subject.name }), waiting ? el("span", { class: "count", "aria-label": `${waiting} decisions wait on you`, text: waiting }) : el("span"));
  };
  document.getElementById("workgroups").replaceChildren(...subjects("workgroup").map((g) => row(g, "workgroup")));
  document.getElementById("designs").replaceChildren(...subjects("design").filter((s) => s.state === "open").map((s) => row(s, "design")));
  for (const fixed of document.querySelectorAll("#sidebar [data-view]")) fixed.setAttribute("aria-current", r.view === fixed.dataset.view ? "page" : "false");
}

const views = { home, workgroup: workgroupView, design: designView, new: newView, projects: projectsView };
let shown = { key: "", update: null };

function render(force) {
  const r = route();
  sidebar();
  const pause = document.getElementById("pause-button");
  pause.textContent = board.paused ? "Resume" : "Pause";
  pause.setAttribute("aria-pressed", board.paused ? "true" : "false");
  const key = JSON.stringify(r);
  if (!force && key === shown.key) {
    shown.update?.();
    return;
  }
  const view = (views[r.view] || home)(r);
  shown = { key, update: view.update };
  main.replaceChildren(view.node);
  main.scrollTop = 0;
}

const connection = document.getElementById("connection");
const connectionLabel = document.getElementById("connection-label");

async function refresh() {
  try {
    board = await call("GET", "/board");
    document.body.dataset.connection = "live";
    connectionLabel.textContent = "";
    connection.title = `Live. The board is as of ${clock(board.as_of)}.`;
    render(false);
  } catch (e) {
    lost();
  }
}

function lost() {
  document.body.dataset.connection = "lost";
  connection.title = "";
  connectionLabel.textContent = board.as_of ? `Connection lost. Showing the board from ${clock(board.as_of)}.` : "Connection lost. Retrying…";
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
const menu = document.getElementById("menu-button");
menu.addEventListener("click", () => {
  const open = document.body.dataset.menu !== "open";
  document.body.dataset.menu = open ? "open" : "closed";
  menu.setAttribute("aria-expanded", open ? "true" : "false");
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
  menu.setAttribute("aria-expanded", "false");
  render(false);
  main.focus({ preventScroll: true });
});
window.addEventListener("beforeunload", (e) => {
  if (Object.values(drafts).some((text) => text && text.trim())) e.preventDefault();
});
refresh().then(follow);
setInterval(refresh, 15000);
