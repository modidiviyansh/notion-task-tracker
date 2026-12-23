// Shared behaviour. Every page works without this file.
(function () {
  "use strict";
  document.documentElement.classList.add("js");

  var dialog = document.getElementById("upadd");
  var input = document.getElementById("upadd-text");
  var preview = document.getElementById("upadd-preview");
  var assigneeSelect = document.getElementById("upadd-assignee");
  var prioritySelect = document.getElementById("upadd-priority");
  var assigneesLoaded = false;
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

  function loadAssignees() {
    if (assigneesLoaded || !assigneeSelect || typeof fetch !== "function") return;
    assigneesLoaded = true;
    fetch("/search/assignees")
      .then(function (res) { return res.ok && !res.redirected ? res.json() : null; })
      .then(function (people) {
        if (!Array.isArray(people)) return;
        people.forEach(function (p) {
          var opt = document.createElement("option");
          opt.value = String(p.id);
          opt.textContent = p.name;
          assigneeSelect.append(opt);
        });
      })
      .catch(function () { assigneesLoaded = false; });
  }

  function openAdd() {
    if (!dialog || !dialog.showModal) return;
    if (searchDialog && searchDialog.open) searchDialog.close();
    loadPriorities();
    loadAssignees();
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
    if (dialog && dialog.showModal && e.target.closest && e.target.closest("[data-upadd]")) {
      e.preventDefault();
      openAdd();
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
    var close = e.target.closest && e.target.closest("[data-close]");
    if (close) close.closest("dialog").close();
    else if (e.target && e.target.tagName === "DIALOG" && e.target.close) e.target.close(); // backdrop click
  });

  if (dialog && dialog.showModal) {
    dialog.addEventListener("close", function () {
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
        openAdd();
      }
    }

    var addTimer, addPending;
    if (input) {
      input.addEventListener("input", function () {
        clearTimeout(addTimer);
        if (addPending) addPending.abort();
        var text = input.value.trim();
        if (!text) {
          preview.textContent = "";
          return;
        }
        addTimer = setTimeout(function () {
          addPending = new AbortController();
          fetch("/tasks/preview?text=" + encodeURIComponent(text), { signal: addPending.signal })
            .then(function (res) {
              // A redirect means the session ended; never show the sign-in page here.
              return res.ok && !res.redirected ? res.text() : "";
            })
            .then(function (html) { preview.innerHTML = html; })
            .catch(function () {});
        }, 200);
      });
    }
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
    closeOpenDialogs();
    var main = document.getElementById("main");
    var at = document.activeElement;
    var had = at && main.contains(at) && at.matches(controls) ? describe(at) : "";
    var x = window.scrollX, y = window.scrollY;
    var lefts = Array.from(main.querySelectorAll(sideways), function (box) { return box.scrollLeft; });
    main.replaceWith(document.adoptNode(fresh));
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
