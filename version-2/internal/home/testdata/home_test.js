"use strict";
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function target() {
  const on = {};
  return {
    addEventListener: (type, f) => (on[type] = on[type] || []).push(f),
    emit: (type, e) => (on[type] || []).forEach((f) => f(e || {})),
  };
}

function classList() {
  const set = new Set();
  return {
    add: (c) => set.add(c),
    remove: (c) => set.delete(c),
    contains: (c) => set.has(c),
  };
}

function main() {
  const cards = [
    {
      draggable: false,
      classList: classList(),
      attrs: { "data-task-id": "10", "data-assignees": "1,3" },
      getAttribute(k) { return this.attrs[k] ?? null; },
      closest(s) {
        if (s.includes("lane-card")) return this;
        if (s === ".lane[data-person-id]") return lane1;
        return null;
      },
    },
    {
      draggable: false,
      classList: classList(),
      attrs: { "data-task-id": "20", "data-assignees": "" },
      getAttribute(k) { return this.attrs[k] ?? null; },
      closest(s) {
        if (s.includes("tray-item")) return this;
        if (s === ".lane[data-person-id]") return null;
        return null;
      },
    },
  ];
  const lane1 = {
    classList: classList(),
    getAttribute: (k) => (k === "data-person-id" ? "1" : null),
    contains: () => false,
  };
  const lane2 = {
    classList: classList(),
    getAttribute: (k) => (k === "data-person-id" ? "2" : null),
    contains: () => false,
    closest: (s) => (s === ".lane[data-person-id]" ? lane2 : null),
  };
  const submitted = [];
  const seenInput = { value: "" };
  let chosen = [];
  const handoffForm = {
    action: "/tasks/0/set",
    setAttribute(k, v) { if (k === "action") this.action = v; },
    querySelector: (s) => (s === 'input[name="was_assignees"]' ? seenInput : null),
    querySelectorAll: () => chosen.map((el) => ({ remove() { chosen = chosen.filter((c) => c !== el); } })),
    appendChild: (el) => chosen.push(el),
    requestSubmit() { submitted.push({ action: this.action, was: seenInput.value, value: chosen.map((c) => c.value).join(",") }); },
  };
  const pop = { open: true, contains: () => false };
  const mainEl = {
    querySelectorAll: (s) => (s.includes("data-task-id") ? cards : []),
  };
  const document = Object.assign(target(), {
    createElement: () => ({}),
    getElementById: (id) => (id === "main" ? mainEl : id === "lane-handoff-form" ? handoffForm : null),
    querySelectorAll: (s) => {
      if (s === ".lane.is-over") return [lane2];
      if (s.includes("details.needs-pop[open]")) return pop.open ? [pop] : [];
      return [];
    },
  });

  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "static", "home.js"), "utf8"), {
    document,
  });

  assert(cards[0].draggable && cards[1].draggable, "wire sets draggable=true");

  // Dragging multi-assignee card from person 1 to person 2 removes 1 and adds 2, preserving 3.
  document.emit("dragstart", {
    target: { closest: (s) => (s.includes("data-task-id") ? cards[0] : null) },
    dataTransfer: { setData() {} },
    preventDefault() {},
  });
  assert(cards[0].classList.contains("is-dragging"), "card gets is-dragging");
  document.emit("dragover", {
    target: { closest: (s) => (s === ".lane[data-person-id]" ? lane2 : null) },
    dataTransfer: {},
    preventDefault() {},
  });
  assert(lane2.classList.contains("is-over"), "target lane gets is-over");
  document.emit("drop", {
    target: { closest: (s) => (s === ".lane[data-person-id]" ? lane2 : null) },
    preventDefault() {},
  });
  assert.deepStrictEqual(submitted, [{ action: "/tasks/10/set", was: "1,3", value: "3,2" }], "multi-assignee handoff preserves co-owner");

  // Dragging from unowned tray assigns to person 2.
  document.emit("dragend");
  document.emit("dragstart", {
    target: { closest: (s) => (s.includes("data-task-id") ? cards[1] : null) },
    dataTransfer: { setData() {} },
    preventDefault() {},
  });
  document.emit("drop", {
    target: { closest: (s) => (s === ".lane[data-person-id]" ? lane2 : null) },
    preventDefault() {},
  });
  assert.deepStrictEqual(submitted[1], { action: "/tasks/20/set", was: "", value: "2" }, "tray drop assigns to target person");

  // Escape closes open popovers.
  let escPrevented = false;
  document.emit("keydown", { key: "Escape", preventDefault() { escPrevented = true; } });
  assert(escPrevented && !pop.open, "Escape closes open details popover");

  // updesk:swap re-wires draggable.
  cards[0].draggable = false;
  document.emit("updesk:swap");
  assert(cards[0].draggable, "updesk:swap re-wires draggable");
}

main();
