// Keyboard shortcuts and board drag and drop. Every page works without this.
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

  document.addEventListener("keydown", function (e) {
    if (e.defaultPrevented || e.isComposing || e.ctrlKey || e.metaKey || e.altKey) return;
    // An open dialog or menu handles its own keys.
    if (document.querySelector("dialog[open]")) return;
    try {
      if (document.querySelector(":popover-open")) return;
    } catch (err) { /* no popover support */ }

    if (e.key === "Escape") {
      if (typing(e.target)) {
        e.target.blur();
        return;
      }
      var back = document.querySelector("[data-back]");
      if (!back || dirty) return;
      e.preventDefault();
      var to = back.getAttribute("href");
      // Return to the list or board the person came from, filters and all.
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

  var board = document.querySelector(".board");
  if (!board) return;

  var scrollKey = "updesk-board-scroll";
  try {
    var saved = JSON.parse(sessionStorage.getItem(scrollKey));
    sessionStorage.removeItem(scrollKey);
    if (saved) {
      board.scrollLeft = saved.x;
      window.scrollTo(0, saved.y);
    }
  } catch (err) { /* storage is off */ }
  board.addEventListener("submit", function () {
    try {
      sessionStorage.setItem(scrollKey, JSON.stringify({ x: board.scrollLeft, y: window.scrollY }));
    } catch (err) { /* storage is off */ }
  });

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
    e.dataTransfer.setData("text/plain", dragged.querySelector(".key").textContent);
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
})();
