// Daily sheet guard: warn before leaving unsaved rows, and save the sheet
// before Add, Submit week or Remove runs. Every page still works without this.
(function () {
  "use strict";

  var sheet = document.querySelector("form.hours-sheet");
  if (!sheet) return;

  var bypassUnload = false;
  var saving = false;

  function isDirty() {
    var els = sheet.querySelectorAll("input");
    for (var i = 0; i < els.length; i++) {
      var el = els[i];
      if (el.type === "hidden") continue;
      if (el.value !== el.defaultValue) return true;
    }
    return false;
  }

  function showError(msg) {
    var main = document.getElementById("main");
    if (!main) return;
    var box = main.querySelector("[data-hours-sheet-error]");
    if (!box) {
      box = document.createElement("p");
      box.className = "flash flash-error";
      box.setAttribute("role", "alert");
      box.setAttribute("data-hours-sheet-error", "");
      var tabs = main.querySelector(".tabs");
      if (tabs && tabs.nextSibling) {
        main.insertBefore(box, tabs.nextSibling);
      } else {
        main.prepend(box);
      }
    }
    box.textContent = msg || "Could not save your hours.";
    window.scrollTo(0, 0);
  }

  function sheetBody(targetForm) {
    var fd = new FormData(sheet);
    var action = targetForm.getAttribute("action") || "";
    var m = /^\/hours\/([1-9][0-9]*)\/delete$/.exec(action);
    if (m) {
      var id = m[1];
      var h = sheet.querySelector('input[name="entry_hours_' + id + '"]');
      var n = sheet.querySelector('input[name="entry_note_' + id + '"]');
      if (h) fd.set("entry_hours_" + id, h.defaultValue);
      if (n) fd.set("entry_note_" + id, n.defaultValue);
    }
    return new URLSearchParams(fd);
  }

  window.addEventListener("beforeunload", function (e) {
    if (!bypassUnload && isDirty()) {
      e.preventDefault();
      e.returnValue = "";
    }
  });

  document.addEventListener("submit", function (e) {
    var form = e.target;
    if (!form || form.method !== "post") return;
    if (form === sheet) {
      if (!e.defaultPrevented) bypassUnload = true;
      return;
    }
    var action = form.getAttribute("action") || "";
    var isTarget = action === "/hours" || action === "/hours/submit" || /^\/hours\/[1-9][0-9]*\/delete$/.test(action);
    if (!isTarget || !isDirty()) return;

    var ask = (e.submitter && e.submitter.getAttribute("data-confirm")) || form.getAttribute("data-confirm");
    if (ask && !window.confirm(ask)) {
      e.preventDefault();
      e.stopPropagation();
      return;
    }

    e.preventDefault();
    e.stopPropagation();
    if (saving || !window.fetch || !window.DOMParser) return;
    saving = true;

    fetch(sheet.getAttribute("action") || "/hours/day", {
      method: "POST",
      body: sheetBody(form),
      headers: { Accept: "text/html" }
    })
      .then(function (res) {
        if (res.status === 401) {
          saving = false;
          bypassUnload = true;
          sheet.submit();
          return null;
        }
        return res.text().then(function (html) { return { res: res, html: html }; });
      })
      .then(function (out) {
        if (!out) return;
        saving = false;
        if (!out.res.ok) {
          var page = new DOMParser().parseFromString(out.html, "text/html");
          var err = page.querySelector("#main .flash-error");
          showError(err ? err.textContent : "Fix the errors on the sheet before continuing.");
          return;
        }
        bypassUnload = true;
        form.submit();
      })
      .catch(function () {
        saving = false;
        showError("Could not save your hours. Try again.");
      });
  }, true);
})();
