// Shared behaviour. Every page works without this file.
(function () {
  "use strict";
  document.documentElement.classList.add("js");

  var dialog = document.getElementById("upadd");
  var input = document.getElementById("upadd-text");
  var preview = document.getElementById("upadd-preview");

  function openAdd() {
    if (!dialog.open) dialog.showModal();
    input.focus();
  }

  function typing(el) {
    return el && (el.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName));
  }

  document.addEventListener("click", function (e) {
    if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey) return;
    if (dialog && dialog.showModal && e.target.closest("[data-upadd]")) {
      e.preventDefault();
      openAdd();
      return;
    }
    var close = e.target.closest("[data-close]");
    if (close) close.closest("dialog").close();
    else if (e.target === dialog) dialog.close(); // a click on the backdrop
  });

  if (dialog && dialog.showModal) {
    document.addEventListener("keydown", function (e) {
      if (e.defaultPrevented || e.isComposing || e.altKey) return;
      var key = (e.key || "").toLowerCase();
      if ((e.ctrlKey || e.metaKey) && !e.shiftKey && key === "k") {
        e.preventDefault();
        openAdd();
      } else if (key === "n" && !e.ctrlKey && !e.metaKey && !dialog.open && !typing(e.target)) {
        e.preventDefault();
        openAdd();
      }
    });

    var timer, pending;
    input.addEventListener("input", function () {
      clearTimeout(timer);
      if (pending) pending.abort();
      var text = input.value.trim();
      if (!text) {
        preview.textContent = "";
        return;
      }
      timer = setTimeout(function () {
        pending = new AbortController();
        fetch("/tasks/preview?text=" + encodeURIComponent(text), { signal: pending.signal })
          .then(function (res) {
            // A redirect means the session ended; never show the sign-in page here.
            return res.ok && !res.redirected ? res.text() : "";
          })
          .then(function (html) { preview.innerHTML = html; })
          .catch(function () {});
      }, 200);
    });
  }

  // A double click or a second Enter must not send the same thing twice.
  var sent = new WeakMap();
  window.addEventListener("pageshow", function () { sent = new WeakMap(); });

  document.addEventListener("submit", function (e) {
    var form = e.target;
    var ask = (e.submitter && e.submitter.getAttribute("data-confirm")) || form.getAttribute("data-confirm");
    if (ask && !window.confirm(ask)) e.preventDefault();
    if (e.defaultPrevented || form.method !== "post") return;
    var button = e.submitter || {};
    var what = button.name + "=" + button.value + "&" + new URLSearchParams(new FormData(form));
    var last = sent.get(form);
    if (last && last.what === what && e.timeStamp - last.at < 10000) e.preventDefault();
    else sent.set(form, { what: what, at: e.timeStamp });
  });

  // Arrowing through a closed select fires "change" at every step in some
  // browsers. Such a choice waits for Enter or for the focus to leave.
  var keyed, waiting, forget;
  function send(el) {
    waiting = null;
    el.form.requestSubmit();
  }
  document.addEventListener("keydown", function (e) {
    var el = e.target;
    if (!el.matches || !el.matches("select[data-autosubmit]")) return;
    if (e.key === "Enter") {
      if (waiting === el) send(el);
      return;
    }
    // Only for a change made by this key press: a list that opens instead is
    // chosen from later, and that choice goes at once.
    keyed = el;
    clearTimeout(forget);
    forget = setTimeout(function () { keyed = null; }, 100);
  });
  document.addEventListener("change", function (e) {
    var el = e.target;
    if (!el.matches("[data-autosubmit]") || !el.form) return;
    if (el === keyed) waiting = el;
    else send(el);
  });
  document.addEventListener("focusout", function (e) {
    if (waiting && e.target === waiting) send(waiting);
  });

  if ("serviceWorker" in navigator) {
    navigator.serviceWorker.register("/sw.js").catch(function () {});
  }
})();
