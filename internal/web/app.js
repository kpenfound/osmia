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
            out.append(el('a', { href: target }, markdownInline(text.slice(i + 1, labelEnd), depth + 1)));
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
  return { view: params.get("view") || "home", id: params.get("id") || "", tab: params.get("tab") || "conversation", unit: params.get("unit") || "" };
}

function go(next) {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(next)) if (value) params.set(key, value);
  location.hash = params.toString();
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

function clock(value) {
  return value ? new Date(value).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" }) : "";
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

function statePill(subject) {
  const [tone, glyph, word] = tones[subject.state] || ["", "○", subject.state];
  const needs = ownerDecisions().some((d) => d.subject === subject.id || (subject.kind === "workstream" && d.workstream === subject.id) || (subject.kind === "workgroup" && d.workgroup === subject.id));
  const pill = el("span", { class: "state", "data-tone": needs ? "needs" : tone }, el("span", { "aria-hidden": "true", text: needs ? "◆" : glyph }), needs ? "needs you" : word);
  return pill;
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

function decisionCard(d) {
  const subject = byID(d.subject);
  const error = el("p", { class: "field-error", role: "alert" });
  const note = el("textarea", { "aria-label": "Your words", placeholder: "Write your answer or note", hidden: true });
  note.value = drafts[d.id] || "";
  note.addEventListener("input", () => (drafts[d.id] = note.value));
  const recommended = (o) => d.recommendation && d.recommendation.toLowerCase().includes(o.label.toLowerCase());
  const choices = el("div", { class: "choices" });
  for (const o of d.options || []) {
    const button = el("button", { type: "button", class: recommended(o) ? "primary" : "", "data-option": o.name, text: o.label });
    button.addEventListener("click", async () => {
      if (o.text && note.hidden) {
        note.hidden = false;
        note.focus();
        return;
      }
      if (o.text && !note.value.trim()) {
        error.textContent = "Write the text this option carries first.";
        return;
      }
      if (o.move === "gone" || o.name === "abandon") {
        const sure = await confirmDanger("Abandon this work?", "The workstream and everything the factory recorded for it are deleted. Your branch and pull request are left as they are.", "Abandon");
        if (!sure) return;
      }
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
  const passed = (d.passed || []).map((p) => el("p", { class: "footnote", text: `${p.by}: ${p.why}` }));
  return el(
    "article",
    { class: "decision", "data-kind": d.kind, "data-decision": d.id },
    el("p", { class: "question", text: d.question }),
    d.detail && el("div", { class: "detail" }, renderMarkdown(d.detail)),
    d.recommendation && el("div", { class: "recommendation" }, renderMarkdown(d.recommendation)),
    passed,
    note,
    choices,
    error,
    el("p", { class: "footnote" }, subject ? `${subject.kind} ${subject.name} ` : "", el("span", { class: "mono", text: d.id }))
  );
}

function tube(workstream, selected) {
  const units = board.subjects.filter((s) => s.kind === "unit" && s.workstream === workstream.id);
  if (!units.length) return null;
  const readout = el("p", { class: "tube-readout", "aria-live": "polite" });
  const cells = units.map((u) => {
    const needs = board.decisions.some((d) => d.subject === u.id);
    const label = `${u.name}: ${needs ? "waits on a decision" : u.state}`;
    const cell = el("button", { type: "button", class: "cell", "data-state": u.state, "data-needs": needs ? "true" : false, "aria-label": label, title: label, "aria-pressed": selected === u.name ? "true" : "false" });
    cell.addEventListener("mouseenter", () => (readout.textContent = label));
    cell.addEventListener("focus", () => (readout.textContent = label));
    cell.addEventListener("click", () => go({ ...route(), tab: "activity", unit: u.name }));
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
  const abandon = el("button", { type: "button", class: "quiet", text: "Abandon" });
  abandon.addEventListener("click", async () => {
    if (!(await confirmDanger(`Abandon ${ws.name}?`, "The workstream and everything the factory recorded for it are deleted. Your branch and pull request are left as they are.", "Abandon"))) return;
    await call("POST", "/transition", { subject: ws.id, to: "gone", note: "abandoned by the owner" }).catch((e) => alert(e.message));
  });
  const project = byID(ws.project);
  return el(
    "section",
    { class: "workstream", "data-workstream": ws.id },
    el("div", { class: "workstream-head" }, el("h3", { text: project ? project.name : ws.name }), statePill(ws), el("span", { class: "hint", text: waitsOn(ws) })),
    ws.data?.status && el("p", { text: ws.data.status }),
    tube(ws, selectedUnit),
    el("div", { class: "meta" }, pr && el("a", { href: pr.url, rel: "noreferrer", target: "_blank", text: `Pull request ${pr.number}${pr.ready ? "" : " (draft)"}` }), el("span", { class: "mono", text: ws.id }), abandon)
  );
}

let dictation = false;
call("GET", "/health").then((h) => (dictation = !!h.dictation)).catch(() => {});

function dictate(input, error) {
  if (!dictation || !navigator.mediaDevices || !window.MediaRecorder) return null;
  const button = el("button", { type: "button", class: "quiet", "aria-label": "Dictate", "aria-pressed": "false", text: "Dictate" });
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
          if (!response.ok) throw new Error(data?.error?.message || "The recording could not be transcribed.");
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

async function conversation(path, sendPath, container) {
  const thread = el("div", { class: "thread" });
  const input = el("textarea", { "aria-label": "Message", placeholder: "Write to the manager" });
  input.value = drafts[sendPath] || "";
  input.addEventListener("input", () => (drafts[sendPath] = input.value));
  const error = el("p", { class: "field-error", role: "alert" });
  const send = el("button", { type: "button", class: "primary", text: "Send" });
  send.addEventListener("click", async () => {
    if (!input.value.trim()) return;
    send.disabled = true;
    try {
      await call("POST", sendPath, { text: input.value.trim() });
      input.value = "";
      delete drafts[sendPath];
    } catch (e) {
      error.textContent = e.message;
    }
    send.disabled = false;
  });
  container.replaceChildren(thread, el("div", { class: "composer" }, input, el("div", { class: "form-actions" }, dictate(input, error), send)), error);
  try {
    const data = await call("GET", path);
    if (!data.messages.length) thread.append(el("p", { class: "hint", text: "Nothing has been said yet. Write a message to start." }));
    for (const m of data.messages) {
      thread.append(el("div", { class: "entry", "data-from": m.from }, el("span", { class: "who", text: `${m.from} ${clock(m.at)}${m.state === "queued" || m.state === "running" ? " (not read yet)" : ""}` }), el("div", { class: "text" }, renderMarkdown(m.text || ""))));
    }
  } catch (e) {
    thread.append(el("p", { class: "field-error", text: e.message }));
  }
}

async function activity(scope, unit, container) {
  const log = el("div", { class: "activity-log" });
  const more = el("button", { type: "button", class: "quiet", text: "Load more" });
  let after = 0;
  const unitSubject = unit && board.subjects.find((s) => s.kind === "unit" && s.name === unit);
  async function load() {
    try {
      const data = await call("GET", `/history/${scope}?after=${after}&limit=200`);
      for (const e of data.events) {
        after = e.seq;
        if (unitSubject && e.subject !== unitSubject.id) continue;
        log.append(el("div", { class: "event" }, el("span", { class: "at", text: clock(e.at) }), el("span", { text: e.actor || e.kind }), el("span", { text: e.summary })));
      }
      more.hidden = data.events.length < 200;
    } catch (e) {
      log.append(el("p", { class: "field-error", text: e.message }));
    }
  }
  more.addEventListener("click", load);
  container.replaceChildren(unit ? el("p", { class: "hint" }, `Showing unit ${unit}. `, el("a", { href: "#", text: "Show everything", onclick: (e) => (e.preventDefault(), go({ ...route(), unit: "" })) })) : "", log, more);
  await load();
  if (!log.children.length) log.append(el("p", { class: "hint", text: "Nothing has happened here yet." }));
}

function home() {
  const waiting = ownerDecisions();
  return el(
    "div",
    { class: "view" },
    el("div", { class: "view-head" }, el("h2", { text: "Needs you" })),
    waiting.length ? el("div", { class: "decisions" }, waiting.map(decisionCard)) : el("p", { class: "hint", text: "Nothing waits on you. Decisions that are yours appear here." })
  );
}

function workgroupView(r) {
  const group = byID(r.id);
  if (!group) return el("div", { class: "view" }, el("p", { class: "hint", text: "This work is finished and has been deleted." }));
  const members = board.subjects.filter((s) => s.kind === "workstream" && s.workgroup === group.id);
  const waiting = ownerDecisions(group.id);
  const body = el("div", {});
  const tab = (name, label) => el("button", { type: "button", role: "tab", class: "quiet", "aria-selected": r.tab === name ? "true" : "false", text: label, onclick: () => go({ ...r, tab: name, unit: "" }) });
  if (r.tab === "activity") activity(members.length === 1 ? members[0].id : group.id, r.unit, body);
  else conversation(`/workgroups/${group.id}/conversation`, `/workgroups/${group.id}/message`, body);
  return el(
    "div",
    { class: "view" },
    el("div", { class: "view-head" }, el("h2", { text: group.name }), el("div", { class: "meta" }, statePill(group), el("span", { class: "mono", text: group.id }))),
    waiting.length ? el("div", { class: "decisions" }, waiting.map(decisionCard)) : null,
    el("div", {}, members.map((m) => workstreamBlock(m, r.unit))),
    el("div", { class: "tabs", role: "tablist" }, tab("conversation", "Conversation"), tab("activity", "Activity")),
    body
  );
}

function designView(r) {
  const session = byID(r.id);
  if (!session) return el("div", { class: "view" }, el("p", { class: "hint", text: "This design session is gone." }));
  const brief = el("div", {});
  const body = el("div", {});
  const error = el("p", { class: "field-error", role: "alert" });
  call("GET", `/documents/${session.id}/brief.md`)
    .then((d) => {
      const start = el("button", { type: "button", class: "primary", text: "Start this work", disabled: session.state !== "open" });
      start.addEventListener("click", async () => {
        try {
          await call("POST", `/design/${session.id}/start`, { revision: d.revision });
        } catch (e) {
          error.textContent = e.message;
        }
      });
      brief.replaceChildren(el("h3", { text: `Brief, revision ${d.revision}` }), el("div", { class: "brief" }, renderMarkdown(d.content || "")), el("div", { class: "form-actions" }, start), error);
    })
    .catch(() => brief.replaceChildren(el("p", { class: "hint", text: "No brief yet. Talk the work through and the designer drafts one." })));
  conversation(`/design/${session.id}/conversation`, `/design/${session.id}/message`, body);
  return el("div", { class: "view" }, el("div", { class: "view-head" }, el("h2", { text: session.name }), el("div", { class: "meta" }, statePill(session))), body, brief);
}

function projectOptions(select) {
  for (const p of subjects("project")) select.append(el("option", { value: p.id, text: p.name }));
  return select;
}

function newView() {
  const error = el("p", { class: "field-error", role: "alert" });
  const projects = subjects("project");
  if (!projects.length) return el("div", { class: "view" }, el("h2", { text: "New work" }), el("p", { class: "hint", text: "Register a project first, under Projects." }));
  const designProject = projectOptions(el("select", { id: "design-project" }));
  const design = el("button", { type: "button", class: "primary", text: "Open a design session" });
  design.addEventListener("click", async () => {
    try {
      const session = await call("POST", "/design", { project: designProject.value });
      go({ view: "design", id: session.id });
    } catch (e) {
      error.textContent = e.message;
    }
  });
  const handProject = projectOptions(el("select", { id: "handin-project", multiple: true, size: Math.min(4, projects.length) }));
  const brief = el("textarea", { id: "handin-brief", rows: 8 });
  const skip = el("input", { type: "checkbox", id: "handin-skip" });
  const hand = el("button", { type: "button", text: "Hand in" });
  hand.addEventListener("click", async () => {
    const chosen = [...handProject.selectedOptions].map((o) => o.value);
    if (!chosen.length || !brief.value.trim()) {
      error.textContent = "Choose at least one project and write the brief.";
      return;
    }
    try {
      const handed = await call("POST", "/handin", { key: `web-${Date.now()}`, projects: chosen, brief: brief.value, skip_debate: skip.checked });
      go({ view: "workgroup", id: handed.workgroup });
    } catch (e) {
      error.textContent = e.message;
    }
  });
  return el(
    "div",
    { class: "view" },
    el("h2", { text: "New work" }),
    el("div", { class: "form" }, el("h3", { text: "Talk it through first" }), el("label", {}, "Project", designProject), el("div", { class: "form-actions" }, design)),
    el("div", { class: "form" }, el("h3", { text: "Or hand in a brief you already have" }), el("label", {}, "Projects, the first is home", handProject), el("label", {}, "Brief", brief), el("label", {}, el("span", {}, skip, " Skip debate")), el("div", { class: "form-actions" }, hand)),
    error
  );
}

function projectsView() {
  const error = el("p", { class: "field-error", role: "alert" });
  const field = (id, label, hint) => {
    const input = el("input", { type: "text", id, placeholder: hint });
    return [el("label", {}, label, input), input];
  };
  const [nameLabel, name] = field("project-name", "Name", "widgets");
  const [upstreamLabel, upstream] = field("project-upstream", "Upstream repository", "owner/repo");
  const [forkLabel, fork] = field("project-fork", "Fork, when you deliver through one", "you/repo");
  const [cloneLabel, clone] = field("project-clone", "Clone on the service's machine", "/home/you/src/repo");
  const [baseLabel, base] = field("project-base", "Base branch", "main");
  const add = el("button", { type: "button", class: "primary", text: "Register project" });
  add.addEventListener("click", async () => {
    try {
      await call("POST", "/projects", { name: name.value.trim(), upstream: upstream.value.trim(), fork: fork.value.trim(), clone: clone.value.trim(), base_branch: base.value.trim() || "main" });
      for (const input of [name, upstream, fork, clone, base]) input.value = "";
      error.textContent = "";
    } catch (e) {
      error.textContent = e.message;
    }
  });
  const list = subjects("project").map((p) => el("div", { class: "workstream" }, el("h3", { text: p.name }), el("div", { class: "meta" }, el("span", { text: p.data.upstream }), el("span", { class: "mono", text: p.data.clone }), el("span", { text: `base ${p.data.base_branch}` }))));
  return el("div", { class: "view" }, el("h2", { text: "Projects" }), list.length ? list : el("p", { class: "hint", text: "No project is registered yet." }), el("div", { class: "form" }, el("h3", { text: "Register a project" }), nameLabel, upstreamLabel, forkLabel, cloneLabel, baseLabel, el("div", { class: "form-actions" }, add), error));
}

function sidebar() {
  const r = route();
  const needs = ownerDecisions().length;
  const count = document.getElementById("needs-count");
  count.hidden = !needs;
  count.textContent = needs;
  const row = (subject, view) => {
    const waiting = ownerDecisions(subject.id).length;
    return el("button", { type: "button", class: "row", "aria-current": r.id === subject.id ? "true" : false, onclick: () => go({ view, id: subject.id }) }, el("span", { "aria-hidden": "true", text: waiting ? "◆" : "●" }), el("span", { class: "title", text: subject.name }), waiting ? el("span", { class: "count", "aria-label": `${waiting} decisions wait on you`, text: waiting }) : el("span"));
  };
  document.getElementById("workgroups").replaceChildren(...subjects("workgroup").map((g) => row(g, "workgroup")));
  document.getElementById("designs").replaceChildren(...subjects("design").filter((s) => s.state === "open").map((s) => row(s, "design")));
  document.querySelector('[data-open="home"]').setAttribute("aria-current", r.view === "home" ? "true" : "false");
}

let rendered = "";

function render(force) {
  const r = route();
  sidebar();
  document.getElementById("pause-button").textContent = board.paused ? "Resume" : "Pause";
  document.getElementById("pause-button").setAttribute("aria-pressed", board.paused ? "true" : "false");
  const typing = main.contains(document.activeElement) && ["TEXTAREA", "INPUT", "SELECT"].includes(document.activeElement.tagName);
  const key = JSON.stringify([r, board.subjects, board.decisions, board.turns.map((t) => [t.id, t.state]), board.operations.map((o) => [o.id, o.state])]);
  if (!force && (key === rendered || typing)) return;
  rendered = key;
  const views = { home, workgroup: () => workgroupView(r), design: () => designView(r), new: newView, projects: projectsView };
  main.replaceChildren((views[r.view] || home)());
}

async function refresh() {
  try {
    board = await call("GET", "/board");
    document.body.dataset.connection = "live";
    document.getElementById("connection-label").textContent = `As of ${clock(board.as_of)}`;
    render(false);
  } catch (e) {
    lost();
  }
}

function lost() {
  document.body.dataset.connection = "lost";
  document.getElementById("connection-label").textContent = board.as_of ? `Connection lost. Showing the board from ${clock(board.as_of)}.` : "Connection lost. Retrying.";
}

function follow() {
  const events = new EventSource(api + "/events");
  events.addEventListener("board", refresh);
  events.onerror = lost;
}

document.getElementById("sidebar").addEventListener("click", (e) => {
  const open = e.target.closest("[data-open]");
  if (open) go({ view: open.dataset.open });
});
document.getElementById("pause-button").addEventListener("click", () => call(board.paused ? "DELETE" : "PUT", "/pause").catch((e) => alert(e.message)));
window.addEventListener("hashchange", () => render(true));
refresh().then(follow);
setInterval(refresh, 15000);
