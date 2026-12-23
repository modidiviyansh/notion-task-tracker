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
}

main().catch((e) => { console.error(e); process.exit(1); });
