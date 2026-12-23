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

  // 5. Description conflict keeps textarea open with typed text, keeps theirs visible above, and skips blur auto-submit.
  {
    const descErrNode = { tagName: "P", className: "", attributes: {}, setAttribute(k, v) { this.attributes[k] = v; }, remove() { this.removed = true; } };
    const makeDescDOM = (val, defVal, errFlashText) => {
      const ta = {
        tagName: "TEXTAREA", id: "", name: "value", type: "textarea", value: val, defaultValue: defVal,
        closest: (s) => (s === ".panel-desc" ? form : null), matches: () => false,
      };
      const view = { hidden: false, closest: (s) => (s === ".panel-desc" ? form : null) };
      const edit = { hidden: true };
      const form = {
        attrs: {},
        classList: { contains: (c) => c === "panel-desc" },
        children: [],
        firstChild: view,
        getAttribute: (n) => (n === "action" ? "/tasks/12/set" : null),
        setAttribute(k, v) { this.attrs[k] = v; },
        removeAttribute(k) { delete this.attrs[k]; },
        hasAttribute(k) { return k in this.attrs; },
        contains: (el) => el === ta || el === view,
        insertBefore(node) { this.inserted = node; },
        requestSubmit() { this.submitted = (this.submitted || 0) + 1; },
        querySelector(s) {
          if (s === 'input[name="field"]') return { value: "body" };
          if (s === ".panel-desc-view") return view;
          if (s === ".panel-desc-edit") return edit;
          if (s === "textarea") return ta;
          if (s === "[data-desc-error]") return this.inserted || null;
          return null;
        },
      };
      ta.form = form;
      return { form, ta, view, edit, errFlashText };
    };
    let loads = 0;
    const oldState = makeDescDOM("My unsaved merge", "Original", "Someone else changed the description.");
    const newState = makeDescDOM("Theirs saved first", "Theirs saved first", "");
    let activeDOM = oldState;
    const p = {
      id: "task-panel",
      classList: { set: new Set(), add(c) { this.set.add(c); }, remove(c) { this.set.delete(c); }, contains(c) { return this.set.has(c); } },
      set innerHTML(_v) { loads++; if (loads >= 2) activeDOM = newState; },
      contains: (el) => el === activeDOM.ta || el === activeDOM.form,
      querySelector(s) {
        if (s === ".panel-desc") return activeDOM.form;
        if (s === ".panel-body") return { scrollTop: 0 };
        return null;
      },
      querySelectorAll(s) {
        if (s === "input, select, textarea") return [activeDOM.ta];
        return [];
      },
      focus() {},
    };
    const doc = Object.assign(target(), {
      body: { classList: { add() {}, remove() {}, contains: () => false } },
      activeElement: null,
      getElementById: (id) => (id === "task-panel" ? p : null),
      querySelector: (s) => (s === "#main > .flash.flash-error" ? { textContent: oldState.errFlashText } : null),
      querySelectorAll: () => [],
      createElement: () => descErrNode,
    });
    const win = Object.assign(target(), { matchMedia: () => ({ matches: true }) });
    vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "static", "panel.js"), "utf8"), {
      document: doc, window: win,
      history: { state: null, pushState(st) { this.state = st; } },
      location: { origin: "https://updesk.example.com", href: "https://updesk.example.com/tasks", pathname: "/tasks", search: "", reload() {} },
      URL, URLSearchParams,
      AbortController: function () { this.signal = {}; this.abort = () => {}; },
      fetch: () => Promise.resolve({ ok: true, status: 200, redirected: false, text: async () => "<div>panel</div>" }),
    });
    const openLink = { href: "https://updesk.example.com/tasks/12", target: "", hasAttribute: () => false, closest: (s) => (s === "a[href]" ? openLink : null) };
    doc.emit("click", { button: 0, target: openLink, preventDefault() {} });
    await new Promise((r) => setTimeout(r, 20));
    doc.emit("updesk:swap", { detail: { form: oldState.form, formKey: "/tasks/12/set|body|" } });
    await new Promise((r) => setTimeout(r, 20));
    assert.strictEqual(newState.ta.value, "My unsaved merge", "typed description must survive conflict");
    assert.strictEqual(newState.edit.hidden, false, "textarea must stay open on conflict");
    assert.strictEqual(newState.view.hidden, false, "their saved description must stay visible above textarea");
    assert(newState.form.hasAttribute("data-conflict"), "conflict marker must be set");
    doc.emit("focusout", { target: newState.ta, relatedTarget: null });
    assert.strictEqual(newState.form.submitted || 0, 0, "focusout must not auto-submit over theirs after conflict");
  }

  // 6. submitPanelHours preserves unsaved /hours/day typing on #main across swap even when first task_id changes.
  {
    const makeSheet = (taskIds, val) => {
      const f = {
        getAttribute: (n) => (n === "action" ? "/hours/day" : null),
        querySelector: (s) => (s === 'input[name="task_id"]' && taskIds.length ? { value: taskIds[0] } : null),
        contains: (el) => el === inp,
      };
      const inp = { form: f, tagName: "INPUT", id: "", name: "task_hours_11", type: "text", value: val, defaultValue: "", closest: () => null, matches: () => false, dispatchEvent() {} };
      return { f, inp };
    };
    const oldSheet = makeSheet(["10", "11"], "2.5");
    const newSheet = makeSheet(["11"], "");
    let mainEl = {
      id: "main",
      contains: (el) => el === oldSheet.inp,
      querySelectorAll: (s) => (s === "input, select, textarea" ? [oldSheet.inp] : []),
      replaceWith(node) { mainEl = node; },
    };
    const freshMain = {
      id: "main",
      contains: (el) => el === newSheet.inp,
      querySelectorAll: (s) => (s === "input, select, textarea" ? [newSheet.inp] : []),
    };
    const panelHoursForm = {
      hasAttribute: (a) => a === "data-panel-hours",
      getAttribute: (n) => (n === "action" ? "/hours" : null),
      querySelector: (s) => (s === 'input[name="task_id"]' ? { value: "10" } : null),
    };
    const p = {
      id: "task-panel",
      classList: { set: new Set(), add(c) { this.set.add(c); }, remove(c) { this.set.delete(c); }, contains(c) { return this.set.has(c); } },
      set innerHTML(_v) {},
      contains: (el) => el === panelHoursForm,
      querySelector: () => ({ scrollTop: 0 }),
      querySelectorAll: () => [],
      focus() {},
    };
    const doc = Object.assign(target(), {
      body: { classList: { add() {}, remove() {}, contains: () => false } },
      activeElement: null,
      getElementById: (id) => (id === "task-panel" ? p : id === "main" ? mainEl : null),
      adoptNode: (n) => n,
      dispatchEvent() {},
      querySelector: () => null,
      querySelectorAll: () => [],
    });
    const win = Object.assign(target(), { matchMedia: () => ({ matches: true }) });
    function FakeDOMParser() {
      this.parseFromString = () => ({ getElementById: () => freshMain, body: { classList: { contains: () => true } } });
    }
    vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "static", "panel.js"), "utf8"), {
      document: doc, window: win, DOMParser: FakeDOMParser,
      FormData: function () { return [["task_id", "10"], ["hours", "1"]]; },
      CustomEvent: function (t, d) { this.type = t; this.detail = d && d.detail; },
      Event: function (t) { this.type = t; },
      history: { state: null, pushState(st) { this.state = st; } },
      location: { origin: "https://updesk.example.com", href: "https://updesk.example.com/hours", pathname: "/hours", search: "", reload() {} },
      URL, URLSearchParams,
      AbortController: function () { this.signal = {}; this.abort = () => {}; },
      fetch: () => Promise.resolve({ ok: true, status: 200, redirected: false, text: async () => "<html></html>" }),
    });
    const openLink = { href: "https://updesk.example.com/tasks/10", target: "", hasAttribute: () => false, closest: (s) => (s === "a[href]" ? openLink : null) };
    doc.emit("click", { button: 0, target: openLink, preventDefault() {} });
    await new Promise((r) => setTimeout(r, 20));
    doc.emit("submit", { target: panelHoursForm, preventDefault() {} });
    await new Promise((r) => setTimeout(r, 20));
    assert.strictEqual(newSheet.inp.value, "2.5", "submitPanelHours must preserve dirty /hours/day input on #main");
  }
}

main().catch((e) => { console.error(e); process.exit(1); });
