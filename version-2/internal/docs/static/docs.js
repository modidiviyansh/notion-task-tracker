// UpDocs editor: formatting buttons, preview without a reload, and a warning
// before unsaved text is left behind. The editor works without any of it.
(function () {
  "use strict";
  var form = document.querySelector(".doc-editor");
  if (!form) return;
  var area = document.getElementById("doc-body");
  var pane = document.getElementById("doc-preview");
  var out = document.getElementById("doc-preview-body");
  var dirty = form.hasAttribute("data-unsaved");
  var timer, latest = 0;

  // Replace the text between from and to, keeping the browser's undo where it can.
  function put(from, to, text, selFrom, selTo) {
    area.focus();
    area.setSelectionRange(from, to);
    if (!document.execCommand || !document.execCommand("insertText", false, text)) {
      area.setRangeText(text, from, to, "end");
      area.dispatchEvent(new Event("input", { bubbles: true }));
    }
    area.setSelectionRange(selFrom, selTo);
  }

  function wrap(before, after, sample) {
    var from = area.selectionStart, to = area.selectionEnd;
    var mid = area.value.slice(from, to) || sample;
    put(from, to, before + mid + after, from + before.length, from + before.length + mid.length);
  }

  function prefix(mark) {
    var v = area.value, end = area.selectionEnd;
    var from = v.lastIndexOf("\n", area.selectionStart - 1) + 1;
    if (area.selectionStart === 0) from = 0;
    var to = v.indexOf("\n", end);
    if (to < 0) to = v.length;
    var text = v.slice(from, to).split("\n").map(function (line) { return mark + line; }).join("\n");
    put(from, to, text, from + mark.length, from + text.length);
  }

  var actions = {
    bold: function () { wrap("**", "**", "bold"); },
    italic: function () { wrap("*", "*", "italic"); },
    heading: function () { prefix("## "); },
    list: function () { prefix("- "); },
    check: function () { prefix("- [ ] "); },
    quote: function () { prefix("> "); },
    code: function () {
      var picked = area.value.slice(area.selectionStart, area.selectionEnd);
      if (picked.indexOf("\n") >= 0) wrap("```\n", "\n```", "code");
      else wrap("`", "`", "code");
    },
    link: function () { wrap("[", "](https://)", "text"); }
  };

  function preview() {
    var data = new FormData();
    data.append("body", area.value);
    var mine = ++latest;
    fetch("/docs/preview", { method: "POST", body: data })
      .then(function (res) {
        // A redirect means the session ended: never show the sign-in page here.
        if (!res.ok || res.redirected) throw new Error("preview");
        return res.text();
      })
      .then(function (html) { if (mine === latest) out.innerHTML = html; })
      .catch(function () { if (mine === latest) out.textContent = "Preview is not available. Your text is still here."; });
  }

  form.addEventListener("click", function (e) {
    var tool = e.target.closest("[data-md]");
    if (tool) {
      actions[tool.getAttribute("data-md")]();
      return;
    }
    var button = e.target.closest("[data-preview]");
    if (button) {
      e.preventDefault();
      pane.hidden = !pane.hidden;
      button.setAttribute("aria-pressed", String(!pane.hidden));
      if (!pane.hidden) preview();
    }
  });

  form.addEventListener("input", function (e) {
    dirty = true;
    if (e.target !== area || pane.hidden) return;
    clearTimeout(timer);
    timer = setTimeout(preview, 400);
  });

  area.addEventListener("keydown", function (e) {
    if (!(e.ctrlKey || e.metaKey) || e.altKey || e.shiftKey) return;
    var key = (e.key || "").toLowerCase();
    if (key === "b") { e.preventDefault(); actions.bold(); }
    else if (key === "i") { e.preventDefault(); actions.italic(); }
    else if (key === "s") { e.preventDefault(); form.requestSubmit(); }
  });

  document.addEventListener("submit", function (e) {
    if (e.target === form && !e.defaultPrevented) dirty = false;
  });
  window.addEventListener("beforeunload", function (e) {
    if (dirty) {
      e.preventDefault();
      e.returnValue = "";
    }
  });
})();
