// Keyboard shortcuts, inline disclosures, multi-select bulk bar and board drag and drop.
// Every page works without this file.
(function () {
  "use strict";
  var views = { "1": "/tasks?tab=focus", "2": "/tasks?tab=mine", "3": "/board" };
  var dirty = false; // unsaved typing: no shortcut may leave the page

  function typing(el) {
    return el && (el.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName));
  }

  function markDirty(e) {
    if (e.target.closest && e.target.closest("[data-guard]")) dirty = true;
  }
  document.addEventListener("input", markDirty);
  document.addEventListener("change", markDirty);
  document.addEventListener("updesk:swap", function () { dirty = false; });

  function closeOpenDisclosures(except) {
    document.querySelectorAll("details.inline-pop[open], details.filter-disc[open]").forEach(function (d) {
      if (d !== except) d.open = false;
    });
  }

  document.addEventListener("toggle", function (e) {
    var d = e.target;
    if (!d || !d.open || !d.matches) return;
    if (d.matches("details.inline-pop, details.filter-disc")) {
      closeOpenDisclosures(d);
    }
  }, true);

  document.addEventListener("click", function (e) {
    if (e.target.closest && e.target.closest("details.inline-pop, details.filter-disc")) return;
    closeOpenDisclosures(null);
  });

  document.addEventListener("keydown", function (e) {
    if (e.defaultPrevented || e.isComposing || e.ctrlKey || e.metaKey || e.altKey) return;
    if (document.querySelector("dialog[open]") || document.body.classList.contains("has-panel")) return;
    try {
      if (document.querySelector(":popover-open")) return;
    } catch (err) { /* no popover support */ }

    if (e.key === "Escape") {
      var openPop = document.querySelector("details.inline-pop[open], details.filter-disc[open]");
      if (openPop) {
        openPop.open = false;
        e.preventDefault();
        return;
      }
      if (typing(e.target)) {
        e.target.blur();
        return;
      }
      var back = document.querySelector("[data-back]");
      if (!back || dirty) return;
      e.preventDefault();
      var to = back.getAttribute("href");
      if (document.referrer) {
        var from = new URL(document.referrer);
        if (from.origin === location.origin && (from.pathname === "/tasks" || from.pathname === "/board" || from.pathname === "/")) {
          to = from.href;
        }
      }
      location.assign(to);
    } else if (!dirty && views.hasOwnProperty(e.key) && !typing(e.target)) {
      e.preventDefault();
      location.assign(views[e.key]);
    }
  });

  function updateBulkBar() {
    var bar = document.getElementById("bulk-form");
    var groups = document.querySelector(".task-groups");
    if (!bar) return;
    var checked = document.querySelectorAll(".row-select:checked");
    var n = checked.length;
    var countEl = bar.querySelector("[data-bulk-count]");
    if (countEl) countEl.textContent = n + " selected";
    bar.hidden = n === 0;
    if (groups) groups.classList.toggle("has-selection", n > 0);
  }

  document.addEventListener("change", function (e) {
    if (e.target && e.target.classList && e.target.classList.contains("row-select")) {
      updateBulkBar();
    }
  });

  document.addEventListener("click", function (e) {
    if (e.target && e.target.closest && e.target.closest("[data-bulk-clear]")) {
      document.querySelectorAll(".row-select:checked").forEach(function (cb) { cb.checked = false; });
      updateBulkBar();
    }
  });

  wire();
  updateBulkBar();
  document.addEventListener("updesk:swap", function () {
    wire();
    updateBulkBar();
  });

  // Enter submits the subtask box; Shift+Enter adds another line.
  document.addEventListener("keydown", function (e) {
    if (e.key !== "Enter" || e.shiftKey || e.isComposing || e.ctrlKey || e.metaKey || e.altKey) return;
    var el = e.target;
    if (!el.matches || !el.matches("#main .add-sub textarea") || !el.form) return;
    e.preventDefault();
    el.form.requestSubmit();
  });
  document.addEventListener("input", function (e) {
    var el = e.target;
    if (!el.matches || !el.matches("#main .sub-input")) return;
    el.style.height = "auto";
    el.style.height = Math.min(el.scrollHeight, 180) + "px";
  });

  function wire() {
    var board = document.querySelector(".board");
    if (!board) return;

    var dragged = null;
    board.querySelectorAll(".task-card").forEach(function (card) { card.draggable = true; });

    function highlight(column) {
      board.querySelectorAll(".column.is-over").forEach(function (c) {
        if (c !== column) c.classList.remove("is-over");
      });
      if (column) column.classList.add("is-over");
    }

    board.addEventListener("dragstart", function (e) {
      dragged = e.target.closest && e.target.closest(".task-card");
      if (!dragged) return;
      e.dataTransfer.effectAllowed = "move";
      var key = dragged.querySelector("select[name=status]");
      e.dataTransfer.setData("text/plain", (key && key.getAttribute("aria-label")) || "task");
      dragged.classList.add("is-dragging");
    });
    board.addEventListener("dragend", function () {
      if (dragged) dragged.classList.remove("is-dragging");
      dragged = null;
      highlight(null);
    });
    board.addEventListener("dragover", function (e) {
      var column = dragged && e.target.closest(".column");
      if (!column) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = "move";
      highlight(column);
    });
    board.addEventListener("drop", function (e) {
      var column = dragged && e.target.closest(".column");
      if (!column) return;
      e.preventDefault();
      highlight(null);
      if (column === dragged.closest(".column")) return;
      var menu = dragged.querySelector("select[name=status]");
      menu.value = column.dataset.status;
      column.querySelector(".column-body").prepend(dragged);
      menu.form.requestSubmit();
    });
  }
})();
