// Shared behaviour. Every page works without this file.
(function () {
  "use strict";
  document.documentElement.classList.add("js");

  var dialog = document.getElementById("upadd");
  var input = document.getElementById("upadd-text");
  var preview = document.getElementById("upadd-preview");
  var dueInput = document.getElementById("upadd-due");
  var assigneeSelect = document.getElementById("upadd-assignee");
  var prioritySelect = document.getElementById("upadd-priority");
  var addNext = document.getElementById("upadd-next");
  var addAnother = document.getElementById("upadd-another");
  var addStatus = document.getElementById("upadd-status");
  var assigneesLoaded = false;
  var assigneesPromise = null;
  var pendingAssignee = "";
  var prioritiesLoaded = false;

  var searchDialog = document.getElementById("upsearch");
  var searchInput = document.getElementById("upsearch-q");
  var searchResults = document.getElementById("upsearch-results");
  var activeHit = -1;

  function loadPriorities() {
    if (prioritiesLoaded || !prioritySelect) return;
    prioritiesLoaded = true;
    [["1", "P1 Urgent"], ["2", "P2 High"], ["3", "P3 Medium"], ["4", "P4 Low"]].forEach(function (pair) {
      var opt = document.createElement("option");
      opt.value = pair[0];
      opt.textContent = pair[1];
      prioritySelect.append(opt);
    });
  }

  function applyPendingAssignee() {
    if (!assigneeSelect) return;
    assigneeSelect.value = pendingAssignee || "";
  }

  function loadAssignees() {
    if (!assigneeSelect || typeof fetch !== "function") return;
    if (assigneesLoaded) {
      applyPendingAssignee();
      return;
    }
    assigneesLoaded = true;
    assigneesPromise = fetch("/search/assignees")
      .then(function (res) { return res.ok && !res.redirected ? res.json() : null; })
      .then(function (people) {
        if (!Array.isArray(people)) return;
        people.forEach(function (p) {
          var opt = document.createElement("option");
          opt.value = String(p.id);
          opt.textContent = p.name;
          assigneeSelect.append(opt);
        });
        applyPendingAssignee();
        if (input && input.value.trim()) refreshPreview();
      })
      .catch(function () { assigneesLoaded = false; assigneesPromise = null; });
  }

  function openAdd(opts) {
    if (!dialog || !dialog.showModal) return;
    if (searchDialog && searchDialog.open) searchDialog.close();
    pendingAssignee = (opts && opts.assignee) ? String(opts.assignee) : "";
    loadPriorities();
    loadAssignees();
    applyPendingAssignee();
    if (addNext) {
      var st = typeof history !== "undefined" ? history.state : null;
      addNext.value = st && st.updeskPanel && st.base ? st.base : "";
    }
    if (!dialog.open) dialog.showModal();
    if (input) input.focus();
  }

  function openSearch(seed) {
    if (!searchDialog || !searchDialog.showModal) return;
    if (dialog && dialog.open) dialog.close();
    if (typeof seed === "string" && seed && searchInput) {
      searchInput.value = seed;
    }
    if (!searchDialog.open) searchDialog.showModal();
    if (searchInput) {
      searchInput.focus();
      if (searchInput.select) searchInput.select();
      if (searchInput.value.trim()) runSearch();
    }
  }

  function typing(el) {
    return el && (el.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName));
  }

  function closeOpenDialogs() {
    if (dialog && dialog.open) dialog.close();
    if (searchDialog && searchDialog.open) searchDialog.close();
  }

  document.addEventListener("click", function (e) {
    if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey) return;
    var upaddEl = dialog && dialog.showModal && e.target.closest && e.target.closest("[data-upadd]");
    if (upaddEl) {
      e.preventDefault();
      var aid = upaddEl.getAttribute ? (upaddEl.getAttribute("data-assignee") || "") : "";
      openAdd({ assignee: aid });
      return;
    }
    if (searchDialog && searchDialog.showModal && e.target.closest && e.target.closest("[data-search-open]")) {
      e.preventDefault();
      var box = document.querySelector(".toolbar .search input[name=q]");
      openSearch(box ? box.value : "");
      return;
    }
    if (searchDialog && searchDialog.open && e.target.closest && e.target.closest(".search-hit")) {
      searchDialog.close();
      return;
    }
    if (dialog && dialog.open && addStatus && addStatus.contains(e.target) && e.target.closest && e.target.closest("a[href]")) {
      dialog.close();
      return;
    }
    var close = e.target.closest && e.target.closest("[data-close]");
    if (close) close.closest("dialog").close();
    else if (e.target && e.target.tagName === "DIALOG" && e.target.close) e.target.close(); // backdrop click
  });

  if (dialog && dialog.showModal) {
    dialog.addEventListener("close", function () {
      pendingAssignee = "";
      if (assigneeSelect) assigneeSelect.value = "";
      if (addAnother) addAnother.checked = false;
      if (addStatus) addStatus.textContent = "";
      if (typeof URLSearchParams === "function" && location.search && typeof history !== "undefined" && history.replaceState) {
        var params = new URLSearchParams(location.search);
        if (params.has("upadd")) {
          params.delete("upadd");
          var qs = params.toString();
          history.replaceState(null, "", location.pathname + (qs ? "?" + qs : "") + (location.hash || ""));
        }
      }
    });

    if (typeof URLSearchParams === "function" && location.search) {
      if (new URLSearchParams(location.search).get("upadd") === "1") {
        if (addAnother) addAnother.checked = true;
        if (addStatus) {
          var okFlash = document.querySelector("#main > .flash.flash-ok");
          if (okFlash) {
            addStatus.textContent = "";
            addStatus.appendChild(okFlash.cloneNode(true));
          }
        }
        openAdd();
      }
    }

    var addTimer, addPending;
    function refreshPreview() {
      clearTimeout(addTimer);
      if (addPending) addPending.abort();
      var text = input ? input.value.trim() : "";
      if (!text) {
        if (preview) preview.textContent = "";
        return;
      }
      addTimer = setTimeout(function () {
        addPending = new AbortController();
        var q = new URLSearchParams();
        q.set("text", text);
        if (dueInput && dueInput.value) q.set("due", dueInput.value);
        if (assigneeSelect && assigneeSelect.value) q.set("assignee", assigneeSelect.value);
        if (prioritySelect && prioritySelect.value) q.set("priority", prioritySelect.value);
        fetch("/tasks/preview?" + q.toString(), { signal: addPending.signal })
          .then(function (res) {
            // A redirect means the session ended; never show the sign-in page here.
            return res.ok && !res.redirected ? res.text() : "";
          })
          .then(function (html) { preview.innerHTML = html; })
          .catch(function () {});
      }, 200);
    }
    if (input) input.addEventListener("input", refreshPreview);
    [dueInput, assigneeSelect, prioritySelect].forEach(function (el) {
      if (el) el.addEventListener("change", refreshPreview);
    });
  }

  function searchHits() {
    return searchResults ? Array.from(searchResults.querySelectorAll(".search-hit")) : [];
  }

  function setActiveHit(index) {
    var hits = searchHits();
    hits.forEach(function (el) {
      el.classList.remove("is-active");
      el.removeAttribute("aria-selected");
    });
    if (!hits.length || index < 0) {
      activeHit = -1;
      return;
    }
    activeHit = ((index % hits.length) + hits.length) % hits.length;
    var el = hits[activeHit];
    el.classList.add("is-active");
    el.setAttribute("aria-selected", "true");
    if (el.scrollIntoView) el.scrollIntoView({ block: "nearest" });
  }

  var searchTimer, searchPending;
  function runSearch() {
    if (!searchInput || !searchResults) return;
    clearTimeout(searchTimer);
    if (searchPending) searchPending.abort();
    var q = searchInput.value.trim();
    if (!q) {
      searchResults.textContent = "";
      activeHit = -1;
      return;
    }
    searchPending = new AbortController();
    fetch("/search?q=" + encodeURIComponent(q) + "&fragment=1", { signal: searchPending.signal })
      .then(function (res) {
        return res.ok && !res.redirected ? res.text() : "";
      })
      .then(function (html) {
        searchResults.innerHTML = html;
        activeHit = -1;
      })
      .catch(function () {});
  }

  if (searchDialog && searchDialog.showModal && searchInput) {
    searchInput.addEventListener("input", function () {
      clearTimeout(searchTimer);
      if (!searchInput.value.trim()) {
        if (searchPending) searchPending.abort();
        searchResults.textContent = "";
        activeHit = -1;
        return;
      }
      searchTimer = setTimeout(runSearch, 150);
    });

    searchDialog.addEventListener("keydown", function (e) {
      var hits = searchHits();
      if (e.key === "ArrowDown") {
        if (!hits.length) return;
        e.preventDefault();
        setActiveHit(activeHit < 0 ? 0 : activeHit + 1);
      } else if (e.key === "ArrowUp") {
        if (!hits.length) return;
        e.preventDefault();
        setActiveHit(activeHit < 0 ? hits.length - 1 : activeHit - 1);
      } else if (e.key === "Enter" && activeHit >= 0 && hits[activeHit]) {
        e.preventDefault();
        var hit = hits[activeHit];
        searchDialog.close();
        hit.click();
      }
    });
  }

  document.addEventListener("keydown", function (e) {
    if (e.defaultPrevented || e.isComposing || e.altKey) return;
    var key = (e.key || "").toLowerCase();
    if ((e.ctrlKey || e.metaKey) && !e.shiftKey && key === "k") {
      if (searchDialog && searchDialog.showModal) {
        e.preventDefault();
        openSearch();
      } else if (dialog && dialog.showModal) {
        e.preventDefault();
        openAdd();
      }
      return;
    }
    var anyOpen = (dialog && dialog.open) || (searchDialog && searchDialog.open);
    if (key === "n" && !e.ctrlKey && !e.metaKey && !anyOpen && !typing(e.target) && dialog && dialog.showModal) {
      e.preventDefault();
      openAdd();
    }
  });

  // Install prompt where the browser offers it.
  var installBtn = document.getElementById("install-app");
  var installPrompt = null;
  if (installBtn) {
    window.addEventListener("beforeinstallprompt", function (e) {
      e.preventDefault();
      installPrompt = e;
      installBtn.hidden = false;
    });
    installBtn.addEventListener("click", function () {
      if (!installPrompt) return;
      var p = installPrompt;
      installPrompt = null;
      installBtn.hidden = true;
      Promise.resolve(p.prompt()).catch(function () {});
    });
    window.addEventListener("appinstalled", function () {
      installPrompt = null;
      installBtn.hidden = true;
    });
  }

  // The server is far from the people who use it, so a click has to answer
  // at once: the button or tick changes and a bar runs along the top while the
  // page is on its way.
  var waits = 0, giveUp;
  function loading(on) {
    var root = document.documentElement;
    if (!root || !root.classList) return;
    waits = on ? waits + 1 : Math.max(0, waits - 1);
    if (waits) root.classList.add("is-loading");
    else root.classList.remove("is-loading");
    clearTimeout(giveUp);
    // A download never brings a new page.
    if (waits && typeof setTimeout === "function") giveUp = setTimeout(still, 8000);
  }
  function still() {
    waits = 0;
    var root = document.documentElement;
    if (root && root.classList) root.classList.remove("is-loading");
    if (document.querySelectorAll) {
      (document.querySelectorAll(".is-busy") || []).forEach(function (el) { el.classList.remove("is-busy"); });
    }
  }
  // A tick fills in before the answer comes; the page that comes back is what is true.
  function working(button) {
    if (!button || !button.classList) return;
    button.classList.add("is-busy");
    if (button.classList.contains("tick")) {
      button.setAttribute("aria-pressed", button.getAttribute("aria-pressed") === "true" ? "false" : "true");
    }
  }
  var download = /export|download|\.csv/i;

  // A link that other scripts left alone is about to load a page.
  window.addEventListener("click", function (e) {
    if (e.defaultPrevented || e.button || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    var link = e.target && e.target.closest && e.target.closest("a[href]");
    if (!link || link.target || link.hasAttribute("download")) return;
    var to = new URL(link.href, location.href);
    if (to.origin !== location.origin || download.test(to.pathname)) return;
    if (to.hash && to.pathname === location.pathname && to.search === location.search) return;
    loading(true);
  });

  // A double click or a second Enter must not send the same thing twice.
  var sent = new WeakMap();
  window.addEventListener("pageshow", function () { sent = new WeakMap(); still(); });

  document.addEventListener("submit", function (e) {
    var form = e.target;
    var ask = (e.submitter && e.submitter.getAttribute("data-confirm")) || form.getAttribute("data-confirm");
    if (ask && !window.confirm(ask)) e.preventDefault();
    if (e.defaultPrevented || form.method === "dialog") return;
    if (form.method !== "post") {
      if (!download.test(form.getAttribute("action") || "")) loading(true);
      return;
    }
    var button = e.submitter || {};
    var what = button.name + "=" + button.value + "&" + new URLSearchParams(new FormData(form));
    var last = sent.get(form);
    if (last && last.what === what && e.timeStamp - last.at < 10000) {
      e.preventDefault();
      return;
    }
    sent.set(form, { what: what, at: e.timeStamp });
    working(e.submitter);
    loading(true);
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
    var fk = formKey(form);
    if (button && button.name) body.append(button.name, button.value);
    queue = queue.then(function () {
      // Accept says a person typed this, so a signed-out answer keeps it.
      // Updesk-Quick asks for the page a redirect leads to in the same answer.
      return fetch(to, { method: "POST", body: body, headers: { Accept: "text/html", "Updesk-Quick": "1" } })
        .then(function (res) {
          if (res.status === 401) return resend(to, body);
          return res.text().then(function (html) {
            loading(false);
            if (button && button.classList) button.classList.remove("is-busy");
            swap(res, html, form, fk);
          });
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

  function formKey(form) {
    if (!form) return "";
    var action = (form.getAttribute && form.getAttribute("action")) || "";
    var field = form.querySelector && form.querySelector('input[name="field"]');
    var taskId = action === "/hours" && form.querySelector && form.querySelector('input[name="task_id"]');
    return [
      action,
      field ? field.value : "",
      taskId ? taskId.value : ""
    ].join("|");
  }

  function controlKey(el) {
    var valKey = (el.type === "checkbox" || el.type === "radio") ? (el.value || "") : "";
    return [formKey(el.form), el.tagName || "", el.id || "", el.name || "", el.type || "", valKey].join("|");
  }

  function normText(s) {
    return String(s == null ? "" : s).replace(/\r\n/g, "\n");
  }

  function readDirty(el) {
    if (!el || !el.tagName) return null;
    var type = (el.type || "").toLowerCase();
    if (el.tagName === "INPUT" && /^(hidden|submit|button|reset|image|file)$/.test(type)) return null;
    if (type === "checkbox" || type === "radio") {
      return el.checked !== el.defaultChecked ? { kind: "check", checked: el.checked } : null;
    }
    if (el.tagName === "SELECT") {
      var opts = Array.from(el.options || []);
      var hasDefault = opts.some(function (o) { return o.defaultSelected; });
      var dirty = hasDefault
        ? opts.some(function (o) { return o.selected !== o.defaultSelected; })
        : (!el.multiple && el.selectedIndex > 0);
      if (!dirty) return null;
      return {
        kind: "select",
        values: opts.filter(function (o) { return o.selected; }).map(function (o) { return o.value; })
      };
    }
    if (normText(el.value) !== normText(el.defaultValue)) {
      return { kind: "value", value: el.value };
    }
    return null;
  }

  function snapshotDirty(root, skipForm, skipFormKey) {
    if (!root || !root.querySelectorAll) return new Map();
    var saved = new Map();
    var counts = Object.create(null);
    var matchByRef = !!(skipForm && root.contains && root.contains(skipForm));
    root.querySelectorAll("input, select, textarea").forEach(function (el) {
      var base = controlKey(el);
      counts[base] = (counts[base] || 0) + 1;
      if (matchByRef ? (skipForm && skipForm.contains(el)) : (skipFormKey && formKey(el.form) === skipFormKey)) {
        return;
      }
      var state = readDirty(el);
      if (state) saved.set(base + "#" + counts[base], state);
    });
    return saved;
  }

  function restoreDirty(root, saved) {
    if (!root || !root.querySelectorAll || !saved || !saved.size) return [];
    var counts = Object.create(null);
    var restored = [];
    root.querySelectorAll("input, select, textarea").forEach(function (el) {
      var base = controlKey(el);
      counts[base] = (counts[base] || 0) + 1;
      var state = saved.get(base + "#" + counts[base]);
      if (!state) return;
      if (state.kind === "check") {
        el.checked = state.checked;
      } else if (state.kind === "select") {
        Array.from(el.options || []).forEach(function (o) {
          o.selected = state.values.indexOf(o.value) !== -1;
        });
      } else {
        el.value = state.value;
      }
      var details = el.closest && el.closest("details");
      if (details) details.open = true;
      if (el.matches && el.matches(".sub-input")) {
        el.style.height = "auto";
        el.style.height = Math.min(el.scrollHeight, 180) + "px";
      }
      restored.push(el);
    });
    return restored;
  }

  function swap(res, html, submittedForm, submittedKey) {
    var page = new DOMParser().parseFromString(html, "text/html");
    var fresh = page.getElementById("main");
    if (!fresh || !page.body.classList.contains("app")) {
      // Signed out, or a page without the menu: go there properly.
      location.assign((res.headers && res.headers.get("Updesk-Location")) || (res.redirected ? res.url : location.href));
      return;
    }
    closeOpenDialogs();
    var main = document.getElementById("main");
    var saved = snapshotDirty(main, submittedForm, submittedKey);
    var at = document.activeElement;
    var had = at && main.contains(at) && at.matches(controls) ? describe(at) : "";
    var x = window.scrollX, y = window.scrollY;
    var lefts = Array.from(main.querySelectorAll(sideways), function (box) { return box.scrollLeft; });
    main.replaceWith(document.adoptNode(fresh));
    var restored = restoreDirty(fresh, saved);
    if (document.querySelector && page.querySelector) {
      var bell = document.querySelector(".toolbar .bell");
      var freshBell = page.querySelector(".toolbar .bell");
      if (bell && freshBell) bell.replaceWith(document.adoptNode(freshBell));
    }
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
    document.dispatchEvent(new CustomEvent("updesk:swap", { detail: { form: submittedForm, formKey: submittedKey } }));
    if (restored.length && typeof Event === "function") {
      restored.forEach(function (el) { el.dispatchEvent(new Event("input", { bubbles: true })); });
    }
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
    if (!el.matches(sendOnChange) || !el.form || (el.hasAttribute && el.hasAttribute("data-no-autosubmit"))) return;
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
