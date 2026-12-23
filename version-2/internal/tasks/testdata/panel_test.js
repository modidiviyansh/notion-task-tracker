"use strict";
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function target() {
  const on = {};
  return {
    addEventListener: (type, f, opt) => (on[type] = on[type] || []).push({ f, cap: !!opt }),
    emit: (type, e) => (on[type] || []).forEach((x) => x.f(e || {})),
  };
}

function runTest({ wide }) {
  const fetched = [];
  const pushed = [];
  const went = [];
  let assigned = null;

  const panelEl = {
    id: "task-panel",
    className: "",
    innerHTML: "",
    textContent: "",
    tabIndex: -1,
    classList: {
      set: new Set(),
      add(c) { this.set.add(c); },
      remove(c) { this.set.delete(c); },
      contains(c) { return this.set.has(c); },
    },
    setAttribute() {},
    contains(el) { return el && el.inPanel; },
    querySelector(sel) {
      if (sel === ".panel-body") return { scrollTop: 0 };
      if (sel === ".sub-input") return { focus() {} };
      return null;
    },
    querySelectorAll() { return []; },
    focus() {},
  };

  const shellEl = {
    classList: {
      set: new Set(),
      add(c) { this.set.add(c); },
      remove(c) { this.set.delete(c); },
      contains(c) { return this.set.has(c); },
    },
    appendChild() {},
  };

  const document = Object.assign(target(), {
    body: {
      classList: {
        set: new Set(),
        add(c) { this.set.add(c); },
        remove(c) { this.set.delete(c); },
        contains(c) { return this.set.has(c); },
      },
      appendChild() {},
    },
    activeElement: null,
    getElementById: (id) => (id === "task-panel" ? panelEl : id === "main" ? { querySelectorAll() {} } : null),
    querySelector: (sel) => (sel === ".shell" ? shellEl : null),
    querySelectorAll: () => [],
    createElement: (tag) => ({ tag, children: [], classList: panelEl.classList, setAttribute() {} }),
  });

  const window = Object.assign(target(), {
    matchMedia: () => ({ matches: wide }),
  });
  const history = {
    state: null,
    pushState(st, _t, url) {
      this.state = st;
      pushed.push({ st, url });
    },
    go(n) {
      went.push(n);
      this.state = null;
      window.emit("popstate", { state: null });
    },
  };

  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "static", "panel.js"), "utf8"), {
    document,
    window,
    history,
    location: { origin: "https://updesk.example.com", href: "https://updesk.example.com/tasks?tab=focus", pathname: "/tasks", search: "?tab=focus", assign(u) { assigned = u; } },
    URL,
    URLSearchParams,
    AbortController: function () { this.signal = {}; this.abort = () => {}; },
    fetch: (url) => {
      fetched.push(url);
      return Promise.resolve({ ok: true, status: 200, redirected: false, url, text: async () => "<div>panel</div>" });
    },
  });

  return { document, window, history, panelEl, shellEl, fetched, pushed, went, assigned: () => assigned };
}

async function main() {
  // 1. Wide screen: same-origin /tasks/<id> opens panel and updates URL; Escape closes it.
  const wide = runTest({ wide: true });
  let prevented = false;
  const link = {
    href: "https://updesk.example.com/tasks/12",
    target: "",
    hasAttribute: () => false,
    closest: (s) => (s === "a[href]" ? link : null),
  };
  wide.document.emit("click", {
    button: 0, ctrlKey: false, metaKey: false, shiftKey: false, altKey: false, defaultPrevented: false,
    target: link, preventDefault() { prevented = true; },
  });
  assert(prevented, "task link click should be intercepted on wide screen");
  assert.deepStrictEqual(wide.pushed.map((p) => p.url), ["/tasks/12"]);
  assert.strictEqual(wide.fetched[0], "/tasks/12?panel=1&next=%2Ftasks%3Ftab%3Dfocus");
  await new Promise((r) => setTimeout(r, 20));
  assert(wide.panelEl.classList.contains("is-open"), "panel should open");
  assert(wide.shellEl.classList.contains("has-panel"), "shell should have has-panel");

  // updesk:swap refreshes open panel.
  wide.document.emit("updesk:swap");
  await new Promise((r) => setTimeout(r, 20));
  assert.strictEqual(wide.fetched.length, 2, "updesk:swap should refresh open panel");

  // Escape closes panel via history.go(-1).
  let escPrevented = false;
  wide.document.emit("keydown", {
    key: "Escape", defaultPrevented: false, isComposing: false, ctrlKey: false, metaKey: false, altKey: false,
    target: { tagName: "BODY" }, preventDefault() { escPrevented = true; }, stopPropagation() {},
  });
  assert(escPrevented, "Escape should close open panel");
  assert.deepStrictEqual(wide.went, [-1]);
  assert(!wide.panelEl.classList.contains("is-open"), "panel should close on popstate");

  // Foreign or non-task links do nothing.
  for (const href of ["https://evil.example/tasks/12", "https://updesk.example.com/tasks/new", "https://updesk.example.com/board"]) {
    let p = false;
    const bad = { href, target: "", hasAttribute: () => false, closest: () => bad };
    wide.document.emit("click", { button: 0, target: bad, preventDefault() { p = true; } });
    assert(!p, "should ignore " + href);
  }

  // 2. Narrow screen: clicking /tasks/12 does nothing.
  const narrow = runTest({ wide: false });
  let narrowPrevented = false;
  const nLink = { href: "https://updesk.example.com/tasks/12", target: "", hasAttribute: () => false, closest: () => nLink };
  narrow.document.emit("click", { button: 0, target: nLink, preventDefault() { narrowPrevented = true; } });
  assert(!narrowPrevented, "narrow screen must navigate normally");
  assert.strictEqual(narrow.fetched.length, 0);

  // 3. Dropdown Escape closes panel on first press; Full page link unwinds history before navigating.
  const extra = runTest({ wide: true });
  const tLink = { href: "https://updesk.example.com/tasks/12", target: "", hasAttribute: () => false, closest: (s) => (s === "a[href]" ? tLink : null) };
  extra.document.emit("click", { button: 0, target: tLink, preventDefault() {} });
  await new Promise((r) => setTimeout(r, 20));
  let selectEscPrevented = false;
  extra.document.emit("keydown", {
    key: "Escape", defaultPrevented: false, isComposing: false, ctrlKey: false, metaKey: false, altKey: false,
    target: { tagName: "SELECT", inPanel: true }, preventDefault() { selectEscPrevented = true; }, stopPropagation() {},
  });
  assert(selectEscPrevented, "first Escape on a select must close panel");
  assert.deepStrictEqual(extra.went, [-1]);

  // Open again, then click Full page [data-no-panel]: unwinds depth and navigates via location.assign.
  extra.document.emit("click", { button: 0, target: tLink, preventDefault() {} });
  await new Promise((r) => setTimeout(r, 20));
  const fullLink = {
    href: "https://updesk.example.com/tasks/12",
    target: "",
    hasAttribute: (a) => a === "data-no-panel",
    getAttribute: (a) => (a === "href" ? "/tasks/12" : null),
    closest: (s) => (s === "a[href]" ? fullLink : null),
  };
  let fullPrevented = false;
  extra.document.emit("click", { button: 0, target: fullLink, preventDefault() { fullPrevented = true; } });
  assert(fullPrevented, "Full page click unwinds panel history first");
  assert.strictEqual(extra.went.length, 2);
  assert.strictEqual(extra.assigned(), "https://updesk.example.com/tasks/12");

  // 4. Description editor puts caret at end and Cancel prevents default on mousedown; Owners stays open and unsent typing survives refresh.
  let caret = null;
  const ta = {
    tagName: "TEXTAREA", name: "body", type: "textarea", value: "hello", defaultValue: "hello",
    scrollHeight: 200, scrollTop: 0,
    focus() {},
    setSelectionRange(a, b) { caret = [a, b]; },
  };
  const descView = { hidden: false };
  const descEdit = { hidden: true };
  const descForm = {
    querySelector: (s) => ({ ".panel-desc-view": descView, ".panel-desc-edit": descEdit, textarea: ta }[s] || null),
    closest: (s) => (s === ".panel-desc" ? descForm : null),
  };
  descView.closest = (s) => (s === ".panel-desc" ? descForm : s === ".panel-desc-view" ? descView : null);
  const cancelBtn = { inPanel: true, closest: (s) => (s === "[data-desc-cancel]" ? cancelBtn : null) };
  let downPrevented = false;
  extra.panelEl.contains = (el) => el && el.inPanel;
  descView.inPanel = true;
  extra.document.emit("click", { button: 0, target: descView, preventDefault() {} });
  assert.deepStrictEqual(caret, [5, 5], "caret must be placed at end of description");
  extra.document.emit("mousedown", { target: cancelBtn, preventDefault() { downPrevented = true; } });
  assert(downPrevented, "mousedown on Cancel must preventDefault for Safari");

  // Refresh preserves dirty comment and keeps .panel-owners open.
  const makeRefreshHarness = () => {
    let ownersOpenBefore = true;
    let ownersRestoredOpen = false;
    const oldCommentForm = {
      getAttribute: () => "/tasks/12/comments",
      querySelector: () => null,
      contains: (el) => el === oldCommentTa,
    };
    const oldCommentTa = { tagName: "TEXTAREA", id: "", name: "body", type: "textarea", form: oldCommentForm, value: "unsent", defaultValue: "", closest: () => null, matches: () => false };
    const oldTickForm = {
      getAttribute: () => "/tasks/13/status",
      querySelector: () => null,
      contains: () => false,
    };
    const newCommentForm = { getAttribute: () => "/tasks/12/comments", querySelector: () => null };
    const newCommentTa = { tagName: "TEXTAREA", id: "", name: "body", type: "textarea", form: newCommentForm, value: "", defaultValue: "", closest: () => null, matches: () => false };
    const newOwners = { open: false };
    let loads = 0;
    const p = {
      id: "task-panel",
      classList: { set: new Set(), add(c) { this.set.add(c); }, remove(c) { this.set.delete(c); }, contains(c) { return this.set.has(c); } },
      set innerHTML(_v) { loads++; },
      contains: () => false,
      querySelector(s) {
        if (loads === 1 && s === ".panel-owners[open]") return ownersOpenBefore ? {} : null;
        if (loads >= 2 && s === ".panel-owners") return newOwners;
        if (s === ".panel-body") return { scrollTop: 0 };
        return null;
      },
      querySelectorAll(s) {
        if (s !== "input, select, textarea") return [];
        return loads >= 2 ? [newCommentTa] : [oldCommentTa];
      },
      focus() {},
    };
    const doc = Object.assign(target(), {
      body: { classList: { add() {}, remove() {}, contains: () => false } },
      activeElement: null,
      getElementById: (id) => (id === "task-panel" ? p : null),
      querySelector: () => null,
      querySelectorAll: () => [],
    });
    const win = Object.assign(target(), { matchMedia: () => ({ matches: true }) });
    vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "static", "panel.js"), "utf8"), {
      document: doc, window: win,
      history: { state: null, pushState(st) { this.state = st; } },
      location: { origin: "https://updesk.example.com", href: "https://updesk.example.com/tasks", pathname: "/tasks", search: "", reload() {} },
      URL, URLSearchParams,
      AbortController: function () { this.signal = {}; this.abort = () => {}; },
      fetch: () => Promise.resolve({ ok: true, status: 200, redirected: false, text: async () => "<div>refreshed</div>" }),
    });
    const openLink = { href: "https://updesk.example.com/tasks/12", target: "", hasAttribute: () => false, closest: (s) => (s === "a[href]" ? openLink : null) };
    doc.emit("click", { button: 0, target: openLink, preventDefault() {} });
    return { doc, oldTickForm, newCommentTa, newOwners, check: () => { ownersRestoredOpen = newOwners.open; return ownersRestoredOpen; } };
  };
  const rh = makeRefreshHarness();
  await new Promise((r) => setTimeout(r, 20));
  rh.doc.emit("updesk:swap", { detail: { form: rh.oldTickForm, formKey: "/tasks/13/status||" } });
  await new Promise((r) => setTimeout(r, 20));
  assert(rh.check(), ".panel-owners must stay open across refresh");
  assert.strictEqual(rh.newCommentTa.value, "unsent", "dirty comment must survive panel refresh");
}

main().catch((e) => { console.error(e); process.exit(1); });
