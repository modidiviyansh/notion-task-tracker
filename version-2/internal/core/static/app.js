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
    if (last && last.what === what && e.timeStamp - last.at < 10000) {
      e.preventDefault();
      return;
    }
    sent.set(form, { what: what, at: e.timeStamp });
    if (form.getAttribute("data-quick") !== null && window.fetch && window.DOMParser) {
      e.preventDefault();
      quick(form, e.submitter);
    }
  });

  // A form marked data-quick is sent without leaving the page, and the page that
  // comes back replaces <main>. Without this file it is an ordinary form.
  // "updesk:swap" is fired on the document for scripts to wire the new page.
  var queue = Promise.resolve(); // one at a time, so the last change wins

  function quick(form, button) {
    var to = (button && button.getAttribute("formaction")) || form.getAttribute("action") || location.href;
    var body = new URLSearchParams(new FormData(form));
    if (button && button.name) body.append(button.name, button.value);
    queue = queue.then(function () {
      // Accept says a person typed this, so a signed-out answer keeps it.
      return fetch(to, { method: "POST", body: body, headers: { Accept: "text/html" } })
        .then(function (res) {
          if (res.status === 401) return resend(to, body);
          return res.text().then(function (html) { swap(res, html); });
        })
        .catch(function () { location.reload(); }); // show what really happened
    });
  }

  // Signed out: send it again as an ordinary form, so that the page which comes
  // back holds what was typed.
  function resend(to, body) {
    var form = document.createElement("form");
    form.method = "post";
    form.action = to;
    form.hidden = true;
    body.forEach(function (value, name) {
      var input = document.createElement("input");
      input.type = "hidden";
      input.name = name;
      input.value = value;
      form.append(input);
    });
    document.body.append(form);
    form.submit();
  }

  var controls = "a, button, input, select, textarea, summary";
  var sideways = ".board, .table-wrap"; // boxes that scroll on their own

  // What a control is, so that its twin can be found in the new page.
  function describe(el) {
    var form = el.form;
    var field = form && form.querySelector("input[name=field]");
    // A button's value tells it apart only among others of its name: alone, it
    // flips with each press (done and todo, pick and unpick).
    var several = el.type === "submit" && el.name && form.querySelectorAll("button[name=" + el.name + "]").length > 1;
    return [el.tagName, el.id, el.name, several ? el.value : "", el.getAttribute("href"),
      form && form.getAttribute("action"), field && field.value].join("|");
  }

  function swap(res, html) {
    var page = new DOMParser().parseFromString(html, "text/html");
    var fresh = page.getElementById("main");
    if (!fresh || !page.body.classList.contains("app")) {
      // Signed out, or a page without the menu: go there properly.
      location.assign(res.redirected ? res.url : location.href);
      return;
    }
    var main = document.getElementById("main");
    var at = document.activeElement;
    var had = at && main.contains(at) && at.matches(controls) ? describe(at) : "";
    var x = window.scrollX, y = window.scrollY;
    var lefts = Array.from(main.querySelectorAll(sideways), function (box) { return box.scrollLeft; });
    main.replaceWith(document.adoptNode(fresh));
    fresh.querySelectorAll(sideways).forEach(function (box, i) { box.scrollLeft = lefts[i] || 0; });
    // A message is at the top, and must not stay hidden above where the page was.
    var news = fresh.querySelector(":scope > .flash:not([data-undo])");
    window.scrollTo(x, news ? 0 : y);
    var wanted = fresh.querySelector("[autofocus]");
    if (wanted) {
      wanted.focus({ preventScroll: !!news });
    } else if (had) {
      var twin = Array.from(fresh.querySelectorAll(controls)).find(function (el) { return describe(el) === had; });
      if (twin) twin.focus({ preventScroll: true });
    }
    document.dispatchEvent(new CustomEvent("updesk:swap"));
  }

  // Arrowing through a closed select, or typing a date, fires "change" at every
  // step in some browsers. Such a choice waits for Enter or for the focus to
  // leave. In a data-quick form, choosing is enough to send it.
  var choosers = "select[data-autosubmit], form[data-quick] select, form[data-quick] input[type=date]";
  var sendOnChange = "[data-autosubmit], form[data-quick] select, form[data-quick] input[type=date], " +
    "form[data-quick] input[type=checkbox], form[data-quick] input[type=radio]";
  var keyed, waiting, forget;
  function send(el) {
    waiting = null;
    el.form.requestSubmit();
  }
  document.addEventListener("keydown", function (e) {
    var el = e.target;
    if (!el.matches || !el.matches(choosers)) return;
    if (e.key === "Enter") {
      if (waiting === el) {
        e.preventDefault(); // or a date field would send the form a second time
        send(el);
      }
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
    if (!el.matches(sendOnChange) || !el.form) return;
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
