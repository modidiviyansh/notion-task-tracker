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

// 1. app.js: data-upadd data-assignee="ID" preselects owner (both async and cached), resets when omitted,
// and data-no-autosubmit prevents bulk row checkboxes from triggering form submit.
async function testAppJSUpAddAssigneeAndBulkCheckbox() {
  const makeOpt = (v, t) => ({ value: v || "", textContent: t || "" });
  const assigneeSelect = Object.assign(target(), {
    options: [makeOpt("", "Auto (you)")],
    value: "",
    append(o) { this.options.push(o); },
  });
  const dialog = Object.assign(target(), {
    open: false,
    showModal() { this.open = true; },
    close() { this.open = false; this.emit("close"); },
  });
  const input = Object.assign(target(), { value: "", focus() {} });
  const prioritySelect = Object.assign(target(), { append() {} });
  const els = {
    upadd: dialog,
    "upadd-text": input,
    "upadd-assignee": assigneeSelect,
    "upadd-priority": prioritySelect,
    "upadd-next": { value: "" },
  };
  const doc = Object.assign(target(), {
    documentElement: { classList: { add() {} } },
    getElementById: (id) => els[id] || null,
    querySelector: () => null,
    createElement: () => makeOpt(),
  });
  const win = Object.assign(target(), { DOMParser: true, fetch: true });
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "..", "core", "static", "app.js"), "utf8"), {
    document: doc,
    window: win,
    navigator: {},
    URLSearchParams,
    history: { state: null },
    location: { href: "https://updesk.example.com/tasks", pathname: "/tasks", search: "", hash: "" },
    fetch: (url) => {
      if (url === "/search/assignees") {
        return Promise.resolve({
          ok: true,
          redirected: false,
          json: async () => [{ id: 1, name: "Asha" }, { id: 7, name: "Karanveer" }],
        });
      }
      return Promise.resolve({ ok: true, redirected: false, text: async () => "" });
    },
    AbortController: function () { this.signal = {}; this.abort = () => {}; },
    FormData: function () { return []; },
    setTimeout,
    clearTimeout,
  });

  // Click button with data-upadd data-assignee="7" before assignees are fetched.
  const btnFor7 = {
    getAttribute: (a) => (a === "data-assignee" ? "7" : null),
    closest: (s) => (s === "[data-upadd]" ? btnFor7 : null),
  };
  doc.emit("click", { button: 0, target: btnFor7, preventDefault() {} });
  await new Promise((r) => setTimeout(r, 20));
  assert(dialog.open, "UpAdd dialog should open");
  assert.strictEqual(assigneeSelect.value, "7", "async loaded assignees should select pending data-assignee=7");

  dialog.close();
  assert.strictEqual(assigneeSelect.value, "", "closing dialog resets owner selection");

  // Click regular UpAdd (no data-assignee) after cache loaded -> stays Auto.
  const plainBtn = {
    getAttribute: () => null,
    closest: (s) => (s === "[data-upadd]" ? plainBtn : null),
  };
  doc.emit("click", { button: 0, target: plainBtn, preventDefault() {} });
  assert.strictEqual(assigneeSelect.value, "", "plain UpAdd must not keep previous data-assignee");

  // Checking a bulk row checkbox (data-no-autosubmit) must NOT call form.requestSubmit().
  let submitted = 0;
  const rowCb = {
    type: "checkbox",
    form: { requestSubmit() { submitted++; } },
    matches: (s) => s.includes("input[type=checkbox]"),
    hasAttribute: (a) => a === "data-no-autosubmit",
  };
  doc.emit("change", { target: rowCb });
  assert.strictEqual(submitted, 0, "data-no-autosubmit checkbox must not auto-submit bulk form");
}

// 2. tasks.js: bulk bar counts selected rows, toggles hidden, clears selection, and closes disclosures.
function testTasksJSBulkBarAndDisclosures() {
  let checkedBoxes = [];
  const countEl = { textContent: "" };
  const barEl = {
    hidden: true,
    querySelector: (s) => (s === "[data-bulk-count]" ? countEl : null),
  };
  const groupsEl = {
    hasSel: false,
    classList: { toggle(c, on) { if (c === "has-selection") groupsEl.hasSel = on; } },
  };
  const d1 = { open: true, matches: (s) => s.includes("inline-pop") };
  const d2 = { open: true, matches: (s) => s.includes("inline-pop") };
  const doc = Object.assign(target(), {
    body: { classList: { contains: () => false } },
    getElementById: (id) => (id === "bulk-form" ? barEl : null),
    querySelector: (s) => {
      if (s === ".task-groups") return groupsEl;
      if (s.includes("inline-pop[open]")) return d1.open ? d1 : d2.open ? d2 : null;
      return null;
    },
    querySelectorAll: (s) => {
      if (s === ".row-select:checked") return checkedBoxes;
      if (s.includes("details.inline-pop[open]")) return [d1, d2].filter((d) => d.open);
      return [];
    },
  });
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "static", "tasks.js"), "utf8"), {
    document: doc,
    location: { origin: "https://updesk.example.com", assign() {} },
    URL,
  });

  const cb1 = { checked: true, classList: { contains: (c) => c === "row-select" } };
  const cb2 = { checked: true, classList: { contains: (c) => c === "row-select" } };
  checkedBoxes = [cb1, cb2];
  doc.emit("change", { target: cb1 });
  assert.strictEqual(barEl.hidden, false, "bulk bar shows when rows selected");
  assert.strictEqual(countEl.textContent, "2 selected");
  assert.strictEqual(groupsEl.hasSel, true);

  // Clear button unchecks and hides bulk bar.
  const clearBtn = { closest: (s) => (s === "[data-bulk-clear]" ? clearBtn : null) };
  doc.emit("click", {
    target: clearBtn,
    // Simulate browser unchecking in callback
  });
  // Update mock list to reflect uncheck
  assert.strictEqual(cb1.checked, false);
  assert.strictEqual(cb2.checked, false);
  checkedBoxes = [];
  doc.emit("change", { target: cb1 });
  assert.strictEqual(barEl.hidden, true, "bulk bar hides when 0 selected");

  // Toggle on d2 closes d1.
  d1.open = true;
  d2.open = true;
  doc.emit("toggle", { target: d2 });
  assert.strictEqual(d1.open, false, "opening one inline disclosure closes others");
  assert.strictEqual(d2.open, true);

  // Escape closes open disclosure.
  let prevented = false;
  doc.emit("keydown", { key: "Escape", defaultPrevented: false, isComposing: false, preventDefault() { prevented = true; } });
  assert(prevented && !d2.open, "Escape closes open inline disclosure");
}

testAppJSUpAddAssigneeAndBulkCheckbox()
  .then(testTasksJSBulkBarAndDisclosures)
  .catch((e) => { console.error(e); process.exit(1); });
