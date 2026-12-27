// Runs app.js and sw.js against a pretend page. See frontend_test.go.
"use strict";
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function load(file, globals) {
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "static", file), "utf8"), globals);
}

function target() {
  const on = {};
  return {
    addEventListener: (type, f) => (on[type] = on[type] || []).push(f),
    emit: (type, e) => (on[type] || []).forEach((f) => f(e || {})),
  };
}

// app.js
const document = Object.assign(target(), {
  documentElement: { classList: { add() {}, remove() {} } },
  getElementById: () => null,
});
const fetched = [];
const window = Object.assign(target(), {
  confirm: () => true,
  DOMParser: true,
  fetch: true,
});
load("app.js", {
  document, window, navigator: {}, URLSearchParams,
  location: { href: "https://updesk.example.com/tasks", reload() {} },
  fetch: (url, opts) => { fetched.push({ url, method: opts.method, body: String(opts.body) }); return new Promise(() => {}); },
  FormData: function (form) { return form.data.slice(); },
  setTimeout, clearTimeout,
});

function submit(form, at, button) {
  const e = {
    target: form, submitter: button, timeStamp: at, defaultPrevented: false,
    preventDefault() { this.defaultPrevented = true; },
  };
  if (form.getAttribute === undefined) form.getAttribute = () => null;
  if (button && button.getAttribute === undefined) button.getAttribute = () => null;
  document.emit("submit", e);
  return !e.defaultPrevented;
}

const form = { method: "post", data: [["body", "hello"]] };
assert(submit(form, 1000), "the first send goes");
assert(!submit(form, 1200), "a double click must not send twice");
form.data = [["body", "hello again"]];
assert(submit(form, 1400), "changed text is a new send");
assert(submit(form, 20000), "much later, the same text may be sent again");
assert(submit(form, 20100, { name: "decision", value: "reject" }), "another button is another send");
window.emit("pageshow");
assert(submit(form, 20200, { name: "decision", value: "reject" }), "a page restored from history works");
// A click answers at once: the bar shows and a tick fills before the server does.
const root = new Set();
document.documentElement.classList = { add: (c) => root.add(c), remove: (c) => root.delete(c) };
const classes = new Set(["tick"]), pressed = { "aria-pressed": "false" };
submit({ method: "post", data: [["value", "done"]] }, 40000, {
  classList: { add: (c) => classes.add(c), remove: (c) => classes.delete(c), contains: (c) => classes.has(c) },
  getAttribute: (n) => pressed[n] ?? null,
  setAttribute: (n, v) => { pressed[n] = v; },
});
assert(root.has("is-loading") && classes.has("is-busy"), "a send must show at once");
assert.strictEqual(pressed["aria-pressed"], "true", "a tick fills in before the answer");
window.emit("pageshow");
assert(!root.has("is-loading"), "coming back to a page clears the bar");

// A data-quick form is sent by fetch instead, button and all.
const quick = {
  method: "post", data: [["field", "status"]],
  getAttribute: (name) => ({ "data-quick": "", action: "/tasks/1/set" })[name] ?? null,
};
assert(!submit(quick, 30000, { name: "value", value: "done" }), "the page must not be left");
assert(!submit(quick, 30100, { name: "value", value: "done" }), "nor on a double click");
const search = { method: "get", data: [] };
assert(submit(search, 1) && submit(search, 2), "searching twice is fine");

function select() {
  let sends = 0;
  const el = {
    matches: (s) => s.includes("data-autosubmit"),
    form: { requestSubmit: () => sends++ },
  };
  return { el, sends: () => sends };
}
const key = (el, name) => document.emit("keydown", { target: el, key: name, preventDefault() {} });
const tick = () => new Promise((done) => setTimeout(done, 150));

async function selects() {
  const mouse = select();
  document.emit("change", { target: mouse.el });
  assert.strictEqual(mouse.sends(), 1, "a choice by mouse sends at once");

  const arrows = select();
  for (let i = 0; i < 3; i++) {
    key(arrows.el, "ArrowDown");
    document.emit("change", { target: arrows.el });
    await tick();
  }
  assert.strictEqual(arrows.sends(), 0, "arrowing through the options must not send");
  key(arrows.el, "Enter");
  assert.strictEqual(arrows.sends(), 1, "Enter sends the choice");
  document.emit("focusout", { target: arrows.el });
  assert.strictEqual(arrows.sends(), 1, "and only once");

  const tabbed = select();
  key(tabbed.el, "ArrowDown");
  document.emit("change", { target: tabbed.el });
  await tick();
  key(tabbed.el, "Tab");
  document.emit("focusout", { target: tabbed.el });
  assert.strictEqual(tabbed.sends(), 1, "leaving the field sends the choice");

  const popup = select(); // the list opens first; the choice comes later
  key(popup.el, "ArrowDown");
  await tick();
  document.emit("change", { target: popup.el });
  assert.strictEqual(popup.sends(), 1, "a choice from the open list sends at once");
}

// sw.js: the copy must be written before the worker may be stopped.
async function worker() {
  const self = Object.assign(target(), {});
  let stored = false;
  const caches = {
    open: async () => ({ put: async () => { stored = true; } }),
  };
  load("sw.js", {
    self, caches, URL, location: { origin: "https://updesk.example.com" },
    fetch: async () => ({ ok: true, clone: () => ({}) }),
  });
  const held = [];
  let answer;
  self.emit("fetch", {
    request: { method: "GET", url: "https://updesk.example.com/static/core/app.css" },
    respondWith: (p) => { answer = p; },
    waitUntil: (p) => held.push(p),
  });
  await answer;
  assert.strictEqual(held.length, 1, "the cache write is not held open");
  await held[0];
  assert(stored, "nothing was cached");
}

async function sentOnce() {
  await tick();
  assert.deepStrictEqual(fetched, [{ url: "/tasks/1/set", method: "POST", body: "field=status&value=done" }]);
}

// A data-quick form's answer: the page that comes back is swapped in.
async function answered({ status = 200, flash = false, buttons = 1 }) {
  const seen = { scroll: null, focus: null, resent: [] };
  // The same button in the old page and the new, its value flipped by the press.
  const control = (value) => ({
    tagName: "BUTTON", id: "", name: "value", type: "submit", value, getAttribute: () => null, matches: () => true,
    form: {
      getAttribute: () => "/tasks/4/set",
      querySelector: () => ({ value: "today" }),
      querySelectorAll: () => new Array(buttons),
    },
    focus() { seen.focus = value; },
  });
  const was = control("1");
  const fresh = {
    querySelectorAll: (s) => (s.startsWith("a, button") ? [control("0")] : []),
    querySelector: (s) => (s.includes(".flash") && flash ? {} : null),
  };
  const document = Object.assign(target(), {
    documentElement: { classList: { add() {}, remove() {} } },
    getElementById: (id) => (id === "main" ? { contains: () => true, querySelectorAll: () => [], replaceWith() {} } : null),
    activeElement: was,
    adoptNode: (node) => node,
    dispatchEvent() {},
    createElement: (tag) => {
      const el = { tag, children: [], append: (c) => el.children.push(c), submit: () => seen.resent.push(el) };
      return el;
    },
    body: { append() {} },
  });
  const DOMParser = function () {
    this.parseFromString = () => ({ getElementById: () => fresh, body: { classList: { contains: () => status !== 401 } } });
  };
  const window = Object.assign(target(), { DOMParser, fetch: true, scrollX: 0, scrollY: 500, scrollTo: (x, y) => { seen.scroll = y; } });
  load("app.js", {
    document, window, DOMParser, navigator: {}, URLSearchParams, CustomEvent: function () {},
    location: { href: "", reload() {}, assign() { seen.left = true; } },
    fetch: async (url, opts) => { seen.accept = opts.headers.Accept; seen.quick = opts.headers["Updesk-Quick"]; return { status, text: async () => "" }; },
    FormData: function () { return [["text", "Order flowers"]]; },
    setTimeout, clearTimeout,
  });
  document.emit("submit", {
    target: { method: "post", getAttribute: (n) => ({ "data-quick": "", action: "/tasks/4/subtasks" })[n] ?? null },
    submitter: { name: "value", value: "1", getAttribute: () => null }, timeStamp: 1, preventDefault() {},
  });
  await tick();
  return seen;
}

async function swaps() {
  let seen = await answered({});
  assert.strictEqual(seen.accept, "text/html", "the server must know a person typed this");
  assert.strictEqual(seen.quick, "1", "the page must come back in the same answer");
  assert.strictEqual(seen.scroll, 500, "the page stays where it was");
  assert.strictEqual(seen.focus, "0", "a button keeps focus when its value flips");
  seen = await answered({ buttons: 2 });
  assert.strictEqual(seen.focus, null, "of two buttons, not the other one");
  seen = await answered({ flash: true });
  assert.strictEqual(seen.scroll, 0, "a message must be in view");
  seen = await answered({ status: 401 });
  assert(!seen.left, "signed out, the typing must not be dropped");
  assert.strictEqual(seen.resent.length, 1, "it is sent again as a page");
  assert.strictEqual(seen.resent[0].action, "/tasks/4/subtasks");
  assert.deepStrictEqual(seen.resent[0].children.map((i) => i.name + "=" + i.value), ["text=Order flowers", "value=1"]);
}

// swap() preserves dirty fields in other forms on #main, except the submitted form.
async function preserveTypingOnSwap() {
  const makeField = ({ form, tagName = "TEXTAREA", name, value = "", defaultValue = "" }) => ({
    form, tagName, id: "", name, type: tagName === "TEXTAREA" ? "textarea" : "text",
    value, defaultValue,
    matches: () => false, closest: () => null,
    dispatchEvent() {},
  });
  const makeForm = (action) => {
    const f = {
      method: "post",
      fields: [],
      getAttribute: (n) => ({ action, "data-quick": action.endsWith("/subtasks") ? "" : null })[n] ?? null,
      querySelector: () => null,
      contains: (el) => f.fields.includes(el),
    };
    return f;
  };
  const oldSub = makeForm("/tasks/4/subtasks");
  const oldSubInput = makeField({ form: oldSub, name: "text", value: "Buy paint", defaultValue: "" });
  oldSub.fields.push(oldSubInput);
  const oldComment = makeForm("/tasks/4/comments");
  const oldCommentBox = makeField({ form: oldComment, name: "body", value: "Draft comment", defaultValue: "" });
  oldComment.fields.push(oldCommentBox);

  const freshSub = makeForm("/tasks/4/subtasks");
  const freshSubInput = makeField({ form: freshSub, name: "text", value: "", defaultValue: "" });
  freshSub.fields.push(freshSubInput);
  const freshComment = makeForm("/tasks/4/comments");
  const freshCommentBox = makeField({ form: freshComment, name: "body", value: "", defaultValue: "" });
  freshComment.fields.push(freshCommentBox);

  const main = {
    contains: (el) => el === oldSub || el === oldSubInput || el === oldCommentBox,
    querySelectorAll: (s) => (s === "input, select, textarea" ? [oldSubInput, oldCommentBox] : []),
    replaceWith() {},
  };
  const fresh = {
    querySelectorAll: (s) => (s === "input, select, textarea" ? [freshSubInput, freshCommentBox] : []),
    querySelector: () => null,
  };
  const document = Object.assign(target(), {
    documentElement: { classList: { add() {}, remove() {} } },
    getElementById: (id) => (id === "main" ? main : null),
    activeElement: null,
    adoptNode: (node) => node,
    dispatchEvent() {},
    body: {},
  });
  const DOMParser = function () {
    this.parseFromString = () => ({ getElementById: () => fresh, body: { classList: { contains: () => true } } });
  };
  const window = Object.assign(target(), { DOMParser, fetch: true, scrollX: 0, scrollY: 0, scrollTo() {} });
  load("app.js", {
    document, window, DOMParser, navigator: {}, URLSearchParams, CustomEvent: function () {},
    location: { href: "", reload() {}, assign() {} },
    fetch: async () => ({ status: 200, text: async () => "" }),
    FormData: function () { return [["text", "Buy paint"]]; },
    setTimeout, clearTimeout,
  });
  document.emit("submit", {
    target: oldSub, submitter: null, timeStamp: 1, preventDefault() {},
  });
  await tick();
  assert.strictEqual(freshCommentBox.value, "Draft comment", "unsent comment must survive quick subtask add");
  assert.strictEqual(freshSubInput.value, "", "submitted form must stay reset");
}

// UpAdd: ?upadd=1 keeps Add another checked, copies ok flash, forwards panel base, and includes pickers in preview.
async function upaddDialog() {
  const previewURLs = [];
  const makeEl = (id, extra) => Object.assign(target(), {
    id, value: "", textContent: "", innerHTML: "", checked: false, open: false, children: [],
    append(c) { this.children.push(c); },
    appendChild(c) { this.children.push(c); },
    focus() {},
  }, extra);
  const dialog = makeEl("upadd", { showModal() { this.open = true; }, close() { this.open = false; this.emit("close"); } });
  const input = makeEl("upadd-text");
  const preview = makeEl("upadd-preview");
  const due = makeEl("upadd-due");
  const assignee = makeEl("upadd-assignee");
  const priority = makeEl("upadd-priority");
  const addNext = makeEl("upadd-next");
  const another = makeEl("upadd-another");
  const status = makeEl("upadd-status");
  const okFlash = { cloneNode: () => ({ textContent: "Added UP-9." }) };
  const els = {
    upadd: dialog, "upadd-text": input, "upadd-preview": preview, "upadd-due": due,
    "upadd-assignee": assignee, "upadd-priority": priority, "upadd-next": addNext,
    "upadd-another": another, "upadd-status": status,
  };
  const document = Object.assign(target(), {
    documentElement: { classList: { add() {}, remove() {} } },
    getElementById: (id) => els[id] || null,
    querySelector: (s) => (s === "#main > .flash.flash-ok" ? okFlash : null),
    createElement: (tag) => ({ tag, value: "", textContent: "" }),
  });
  const window = Object.assign(target(), { DOMParser: true, fetch: true });
  load("app.js", {
    document, window, navigator: {}, URLSearchParams,
    history: { state: { updeskPanel: "/tasks/5", base: "/board?project=2", depth: 1 }, replaceState() {} },
    location: { href: "https://updesk.example.com/board?project=2&upadd=1", pathname: "/board", search: "?project=2&upadd=1", hash: "" },
    fetch: (url) => { previewURLs.push(url); return Promise.resolve({ ok: true, redirected: false, text: async () => "ok" }); },
    AbortController: function () { this.signal = {}; this.abort = () => {}; },
    FormData: function () { return []; },
    setTimeout, clearTimeout,
  });
  assert(dialog.open, "upadd=1 opens dialog");
  assert(another.checked, "upadd=1 keeps Add another ticked");
  assert.strictEqual(status.children.length, 1, "Added UP-n flash is shown inside dialog");
  assert.strictEqual(addNext.value, "/board?project=2", "next carries underlying list when panel is open");

  input.value = "Call printer";
  due.value = "2026-04-05";
  due.emit("change");
  await new Promise((r) => setTimeout(r, 250));
  assert(previewURLs.some((u) => u.includes("text=Call+printer") && u.includes("due=2026-04-05")),
    "preview URL should include pickers: " + JSON.stringify(previewURLs));

  dialog.close();
  assert(!another.checked, "closing dialog resets Add another");
  assert.strictEqual(status.textContent, "", "closing dialog clears status");
}

// swap() preserves dirty /hours/day sheet fields even if the first task_id row changes.
async function preserveHoursSheetOnSwap() {
  const makeSheet = (taskIds, vals) => {
    const f = {
      method: "post",
      fields: [],
      getAttribute: (n) => (n === "action" ? "/hours/day" : null),
      querySelector: (s) => (s === 'input[name="task_id"]' && taskIds.length ? { value: taskIds[0] } : null),
      contains: (el) => f.fields.includes(el),
    };
    vals.forEach((v) => {
      f.fields.push({
        form: f, tagName: "INPUT", id: "", name: v.name, type: "text",
        value: v.value, defaultValue: v.def || "",
        matches: () => false, closest: () => null, dispatchEvent() {},
      });
    });
    return f;
  };
  const undoForm = {
    method: "post",
    getAttribute: (n) => ({ "data-quick": "", action: "/tasks/1/set" })[n] ?? null,
    querySelector: (s) => (s === 'input[name="field"]' ? { value: "status" } : null),
    contains: () => false,
  };
  const oldSheet = makeSheet(["10", "11"], [{ name: "task_hours_11", value: "2.5", def: "" }]);
  const freshSheet = makeSheet(["11"], [{ name: "task_hours_11", value: "", def: "" }]);
  const main = {
    contains: (el) => oldSheet.contains(el),
    querySelectorAll: (s) => (s === "input, select, textarea" ? oldSheet.fields : []),
    replaceWith() {},
  };
  const fresh = {
    querySelectorAll: (s) => (s === "input, select, textarea" ? freshSheet.fields : []),
    querySelector: () => null,
  };
  const document = Object.assign(target(), {
    documentElement: { classList: { add() {}, remove() {} } },
    getElementById: (id) => (id === "main" ? main : null),
    activeElement: null,
    adoptNode: (node) => node,
    dispatchEvent() {},
    body: {},
  });
  const DOMParser = function () {
    this.parseFromString = () => ({ getElementById: () => fresh, body: { classList: { contains: () => true } } });
  };
  const window = Object.assign(target(), { DOMParser, fetch: true, scrollX: 0, scrollY: 0, scrollTo() {} });
  load("app.js", {
    document, window, DOMParser, navigator: {}, URLSearchParams, CustomEvent: function () {},
    location: { href: "", reload() {}, assign() {} },
    fetch: async () => ({ status: 200, text: async () => "" }),
    FormData: function () { return [["field", "status"]]; },
    setTimeout, clearTimeout,
  });
  document.emit("submit", { target: undoForm, submitter: null, timeStamp: 1, preventDefault() {} });
  await tick();
  assert.strictEqual(freshSheet.fields[0].value, "2.5", "/hours/day typing must survive swap when first task_id changes");
}

selects().then(sentOnce).then(swaps).then(preserveTypingOnSwap).then(preserveHoursSheetOnSwap).then(upaddDialog).then(worker).catch((e) => { console.error(e.message); process.exit(1); });
