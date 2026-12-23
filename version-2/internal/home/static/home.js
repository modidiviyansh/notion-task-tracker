// Progressive enhancement for UpNext: drag cards between lanes and close open popovers.
// Every action works without this file.
(function () {
  "use strict";

  var dragged = null;

  function wire() {
    var main = document.getElementById("main");
    if (!main) return;
    main.querySelectorAll(".lane-card[data-task-id], .tray-item[data-task-id]").forEach(function (el) {
      el.draggable = true;
    });
  }

  function highlight(lane) {
    document.querySelectorAll(".lane.is-over").forEach(function (el) {
      if (el !== lane) el.classList.remove("is-over");
    });
    if (lane) lane.classList.add("is-over");
  }

  function nextAssignees(card, fromPerson, toPerson) {
    var raw = (card.getAttribute("data-assignees") || "").split(",").filter(Boolean);
    var out = [];
    raw.forEach(function (id) {
      if (id !== fromPerson && out.indexOf(id) === -1) out.push(id);
    });
    if (toPerson && out.indexOf(toPerson) === -1) out.push(toPerson);
    return out;
  }

  function handoff(card, fromPerson, toPerson) {
    var taskId = card.getAttribute("data-task-id");
    var form = document.getElementById("lane-handoff-form");
    if (!taskId || !form) return;
    form.setAttribute("action", "/tasks/" + taskId + "/set");
    // Send what was on screen and what it should become; the server merges.
    form.querySelector('input[name="was_assignees"]').value = card.getAttribute("data-assignees") || "";
    form.querySelectorAll('input[name="assignee"]').forEach(function (el) { el.remove(); });
    nextAssignees(card, fromPerson, toPerson).forEach(function (id) {
      var el = document.createElement("input");
      el.type = "hidden";
      el.name = "assignee";
      el.value = id;
      form.appendChild(el);
    });
    if (form.requestSubmit) form.requestSubmit();
    else form.submit();
  }

  document.addEventListener("dragstart", function (e) {
    var item = e.target.closest && e.target.closest(".lane-card[data-task-id], .tray-item[data-task-id]");
    if (!item || !item.draggable) return;
    if (e.target.closest && e.target.closest("button, select, input, summary, details")) {
      e.preventDefault();
      return;
    }
    dragged = item;
    if (e.dataTransfer) {
      e.dataTransfer.effectAllowed = "move";
      e.dataTransfer.setData("text/plain", item.getAttribute("data-task-id") || "");
    }
    item.classList.add("is-dragging");
  });

  document.addEventListener("dragend", function () {
    if (dragged) dragged.classList.remove("is-dragging");
    dragged = null;
    highlight(null);
  });

  document.addEventListener("dragover", function (e) {
    if (!dragged) return;
    var lane = e.target.closest && e.target.closest(".lane[data-person-id]");
    if (!lane) return;
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = "move";
    highlight(lane);
  });

  document.addEventListener("dragleave", function (e) {
    var lane = e.target.closest && e.target.closest(".lane[data-person-id]");
    if (!lane) return;
    if (!e.relatedTarget || !lane.contains(e.relatedTarget)) {
      lane.classList.remove("is-over");
    }
  });

  document.addEventListener("drop", function (e) {
    if (!dragged) return;
    var lane = e.target.closest && e.target.closest(".lane[data-person-id]");
    if (!lane) return;
    e.preventDefault();
    highlight(null);
    var fromLane = dragged.closest(".lane[data-person-id]");
    var fromPerson = fromLane ? fromLane.getAttribute("data-person-id") : "";
    var toPerson = lane.getAttribute("data-person-id") || "";
    if (!toPerson || fromPerson === toPerson) return;
    handoff(dragged, fromPerson, toPerson);
  });

  document.addEventListener("click", function (e) {
    document.querySelectorAll("details.needs-pop[open], details.give-to[open]").forEach(function (d) {
      if (!d.contains(e.target)) d.open = false;
    });
  });

  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape") return;
    var open = document.querySelectorAll("details.needs-pop[open], details.give-to[open]");
    if (!open.length) return;
    open.forEach(function (d) { d.open = false; });
    e.preventDefault();
  });

  wire();
  document.addEventListener("updesk:swap", wire);
})();
