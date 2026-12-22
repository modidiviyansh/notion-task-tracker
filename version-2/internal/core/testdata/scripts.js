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
  documentElement: { classList: { add() {} } },
  getElementById: () => null,
});
const window = Object.assign(target(), { confirm: () => true });
load("app.js", {
  document, window, navigator: {}, URLSearchParams,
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

selects().then(worker).catch((e) => { console.error(e.message); process.exit(1); });
