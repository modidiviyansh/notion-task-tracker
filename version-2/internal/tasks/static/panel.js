// Task side panel on wide screens. Every page works without this file.
(function () {
  "use strict";

  var wide = window.matchMedia ? window.matchMedia("(min-width: 861px)") : { matches: false };
  var panel = null;
  var baseURL = location.pathname + location.search;
  var currentURL = "";
  var depth = 0;
  var pending = null;
  var hoursSending = false;

  function isOpen() {
    return !!(panel && panel.classList.contains("is-open"));
  }

  function typing(el) {
    return el && (el.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName));
  }

  function taskHref(link) {
    if (!link || link.target || link.hasAttribute("download") || link.hasAttribute("data-no-panel")) return null;
    var url;
    try {
      url = new URL(link.href, location.href);
    } catch (err) {
      return null;
    }
    if (url.origin !== location.origin) return null;
    if (!/^\/tasks\/([1-9][0-9]*)$/.test(url.pathname)) return null;
    return url;
  }

  function ensurePanel() {
    if (panel) return panel;
    panel = document.getElementById("task-panel");
    if (!panel) {
      panel = document.createElement("aside");
      panel.id = "task-panel";
      panel.className = "task-panel";
      panel.setAttribute("aria-label", "Task details");
      panel.tabIndex = -1;
      var shell = document.querySelector(".shell") || document.body;
      shell.appendChild(panel);
    }
    return panel;
  }

  function markSelected() {
    document.querySelectorAll(".is-panel-active").forEach(function (el) {
      el.classList.remove("is-panel-active");
    });
    if (!isOpen() || !currentURL) return;
    var taskPath = currentURL.split(/[?#]/)[0];
    var main = document.getElementById("main");
    if (!main) return;
    main.querySelectorAll("a[href]").forEach(function (a) {
      var u;
      try { u = new URL(a.href, location.href); } catch (err) { return; }
      if (u.origin === location.origin && u.pathname === taskPath) {
        var row = a.closest(".trow, .task-card, .task-row, .cal-item");
        if (row) row.classList.add("is-panel-active");
      }
    });
  }

  function hidePanel() {
    if (pending) {
      pending.abort();
      pending = null;
    }
    currentURL = "";
    depth = 0;
    if (panel) {
      panel.classList.remove("is-open");
      panel.textContent = "";
    }
    var shell = document.querySelector(".shell");
    if (shell) shell.classList.remove("has-panel");
    document.body.classList.remove("has-panel");
    markSelected();
  }

  function closePanel() {
    if (history.state && history.state.updeskPanel && history.state.depth) {
      history.go(-history.state.depth);
    } else {
      hidePanel();
    }
  }

  function openTask(target, push) {
    if (!isOpen()) {
      baseURL = location.pathname + location.search;
      depth = 0;
    }
    if (push) {
      depth += 1;
      history.pushState({ updeskPanel: target, base: baseURL, depth: depth }, "", target);
    }
    currentURL = target;
    loadPanel(target, { focusPanel: true });
  }

  function describeControl(el) {
    if (!el || !panel || !panel.contains(el)) return null;
    if (el.classList.contains("sub-input")) return ".sub-input";
    var form = el.form;
    var field = form && form.querySelector("input[name=field]");
    if (el.name && field && /^[a-z]+$/.test(field.value) && /^[a-z_]+$/.test(el.name)) {
      return 'form:has(input[name=field][value="' + field.value + '"]) [name="' + el.name + '"]';
    }
    if (el.name && /^[a-z_]+$/.test(el.name)) return '[name="' + el.name + '"]';
    return null;
  }

  function loadPanel(target, opts) {
    opts = opts || {};
    var u = new URL(target, location.href);
    var q = new URLSearchParams(u.search);
    q.set("panel", "1");
    q.set("next", baseURL);
    var fetchURL = u.pathname + "?" + q.toString();

    if (pending) pending.abort();
    pending = new AbortController();

    var p = ensurePanel();
    var body = p.querySelector(".panel-body");
    var scrollTop = opts.refresh && body ? body.scrollTop : 0;
    var focusSel = opts.refresh ? describeControl(document.activeElement) : null;

    fetch(fetchURL, { headers: { Accept: "text/html" }, signal: pending.signal })
      .then(function (res) {
        if (res.status === 401 || (res.redirected && new URL(res.url, location.href).pathname === "/login")) {
          location.assign(target);
          return null;
        }
        if (!res.ok) {
          if (opts.refresh) {
            closePanel();
            return null;
          }
          location.assign(target);
          return null;
        }
        return res.text();
      })
      .then(function (html) {
        if (html === null) return;
        p.innerHTML = html;
        p.classList.add("is-open");
        var shell = document.querySelector(".shell");
        if (shell) shell.classList.add("has-panel");
        document.body.classList.add("has-panel");
        markSelected();

        var newBody = p.querySelector(".panel-body");
        if (opts.refresh && newBody) {
          newBody.scrollTop = scrollTop;
        }
        if (focusSel) {
          var twin = p.querySelector(focusSel);
          if (twin) twin.focus({ preventScroll: true });
        } else if (u.hash) {
          var section = p.querySelector("#panel-" + u.hash.slice(1));
          if (section && section.scrollIntoView) section.scrollIntoView();
        } else if (opts.focusPanel) {
          p.focus({ preventScroll: true });
        }
      })
      .catch(function () {});
  }

  function openDesc(form) {
    var view = form.querySelector(".panel-desc-view");
    var edit = form.querySelector(".panel-desc-edit");
    var ta = form.querySelector("textarea");
    if (!view || !edit || !ta) return;
    view.hidden = true;
    edit.hidden = false;
    ta.focus();
  }

  function resetDesc(form) {
    var view = form.querySelector(".panel-desc-view");
    var edit = form.querySelector(".panel-desc-edit");
    var ta = form.querySelector("textarea");
    if (!view || !edit || !ta) return;
    ta.value = ta.defaultValue;
    edit.hidden = true;
    view.hidden = false;
  }

  function submitDesc(form) {
    var ta = form.querySelector("textarea");
    if (!ta) return;
    var norm = function (s) { return s.replace(/\r\n/g, "\n"); };
    if (norm(ta.value) !== norm(ta.defaultValue)) {
      form.requestSubmit();
    } else {
      resetDesc(form);
    }
  }

  // Turn plain-text "UP-12" keys in flash messages into links to /tasks/12.
  function linkifyFlashes() {
    var flashes = document.querySelectorAll("#main > .flash");
    flashes.forEach(function (flash) {
      Array.from(flash.childNodes).forEach(function (node) {
        if (node.nodeType !== 3 || !/\bUP-[1-9][0-9]*\b/.test(node.nodeValue)) return;
        var frag = document.createDocumentFragment();
        var text = node.nodeValue;
        var re = /\bUP-([1-9][0-9]*)\b/g;
        var last = 0;
        var m;
        while ((m = re.exec(text)) !== null) {
          if (m.index > last) frag.appendChild(document.createTextNode(text.slice(last, m.index)));
          var a = document.createElement("a");
          a.href = "/tasks/" + m[1];
          a.textContent = m[0];
          frag.appendChild(a);
          last = re.lastIndex;
        }
        if (last < text.length) frag.appendChild(document.createTextNode(text.slice(last)));
        flash.replaceChild(frag, node);
      });
    });
  }

  // Show a 409 confirm prompt (open subtasks / hand on) inside the panel.
  function handleConfirmSwap(confirmBtn) {
    var card = confirmBtn.closest("section");
    if (!card || !panel) return false;
    var clone = card.cloneNode(true);
    clone.classList.add("panel-confirm");
    var cancel = clone.querySelector("a.btn");
    var form = clone.querySelector("form");
    var body = panel.querySelector(".panel-body");
    if (!body) return false;
    body.textContent = "";
    body.appendChild(clone);

    function restoreMain() {
      return fetch(baseURL, { headers: { Accept: "text/html" } })
        .then(function (res) { return res.ok ? res.text() : ""; })
        .then(function (html) {
          if (!html) return;
          var page = new DOMParser().parseFromString(html, "text/html");
          var fresh = page.getElementById("main");
          var main = document.getElementById("main");
          if (fresh && main) main.replaceWith(document.adoptNode(fresh));
          linkifyFlashes();
        });
    }

    restoreMain();
    if (cancel) {
      cancel.addEventListener("click", function (e) {
        e.preventDefault();
        if (isOpen()) loadPanel(currentURL, { refresh: true });
      });
    }
    if (form) {
      form.setAttribute("data-quick", "");
    }
    return true;
  }

  function submitPanelHours(form) {
    if (hoursSending) return;
    hoursSending = true;
    var body = new URLSearchParams(new FormData(form));
    fetch(form.getAttribute("action") || "/hours", {
      method: "POST",
      body: body,
      headers: { Accept: "text/html" },
    })
      .then(function (res) {
        return res.text().then(function (html) { return { res: res, html: html }; });
      })
      .then(function (out) {
        hoursSending = false;
        if (out.res.status === 401) {
          form.removeAttribute("data-panel-hours");
          form.submit();
          return;
        }
        var page = new DOMParser().parseFromString(out.html, "text/html");
        var fresh = page.getElementById("main");
        if (out.res.status >= 400) {
          var errEl = fresh && fresh.querySelector(".flash-error");
          var box = panel && panel.querySelector("[data-hours-error]");
          if (box) {
            box.textContent = errEl ? errEl.textContent : "Could not log hours.";
            box.hidden = false;
          }
          return;
        }
        var main = document.getElementById("main");
        if (fresh && main && page.body.classList.contains("app")) {
          main.replaceWith(document.adoptNode(fresh));
          document.dispatchEvent(new CustomEvent("updesk:swap"));
        } else if (isOpen()) {
          loadPanel(currentURL, { refresh: true });
        }
      })
      .catch(function () {
        hoursSending = false;
      });
  }

  document.addEventListener("click", function (e) {
    if (e.defaultPrevented || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;

    if (panel && panel.contains(e.target)) {
      if (e.target.closest("[data-panel-close]")) {
        e.preventDefault();
        closePanel();
        return;
      }
      var cancelBtn = e.target.closest("[data-desc-cancel]");
      if (cancelBtn) {
        e.preventDefault();
        resetDesc(cancelBtn.closest(".panel-desc"));
        return;
      }
      var view = e.target.closest(".panel-desc-view");
      if (view && !e.target.closest("a")) {
        e.preventDefault();
        openDesc(view.closest(".panel-desc"));
        return;
      }
    }

    if (!wide.matches) return;
    var link = e.target.closest && e.target.closest("a[href]");
    var url = taskHref(link);
    if (!url) return;
    if (!isOpen() && url.pathname === location.pathname) return;

    e.preventDefault();
    openTask(url.pathname + url.search + url.hash, true);
  });

  document.addEventListener("keydown", function (e) {
    if (panel && panel.contains(e.target)) {
      if (e.key === "Enter" && !e.shiftKey && !e.isComposing && !e.ctrlKey && !e.metaKey && !e.altKey) {
        if (e.target.matches && e.target.matches(".sub-input") && e.target.form) {
          e.preventDefault();
          e.target.form.requestSubmit();
          return;
        }
        if (e.target.matches && e.target.matches(".panel-title")) {
          e.preventDefault();
          e.target.blur();
          return;
        }
      }
      if ((e.key === "Enter" || e.key === " ") && e.target.matches && e.target.matches(".panel-desc-view")) {
        e.preventDefault();
        openDesc(e.target.closest(".panel-desc"));
        return;
      }
      if (e.key === "Enter" && (e.ctrlKey || e.metaKey) && e.target.closest && e.target.closest(".panel-desc-edit")) {
        e.preventDefault();
        submitDesc(e.target.closest(".panel-desc"));
        return;
      }
    }

    if (!isOpen() || e.key !== "Escape" || e.defaultPrevented || e.isComposing || e.ctrlKey || e.metaKey || e.altKey) return;
    if (document.querySelector("dialog[open]")) return;
    try {
      if (document.querySelector(":popover-open")) return;
    } catch (err) { /* no popover support */ }

    if (typing(e.target)) {
      if (panel && panel.contains(e.target)) {
        if (e.target.closest(".panel-desc")) {
          resetDesc(e.target.closest(".panel-desc"));
        } else if (e.target.closest(".panel-title-form")) {
          e.target.value = e.target.defaultValue;
        }
        e.target.blur();
        e.preventDefault();
        e.stopPropagation();
      }
      return;
    }

    e.preventDefault();
    e.stopPropagation();
    closePanel();
  }, true);

  document.addEventListener("change", function (e) {
    var el = e.target;
    if (!panel || !panel.contains(el)) return;
    if (el.matches && el.matches(".panel-title") && el.form) {
      if (el.value.trim() !== el.defaultValue.trim()) el.form.requestSubmit();
    }
  });

  document.addEventListener("input", function (e) {
    var el = e.target;
    if (!panel || !panel.contains(el)) return;
    if (el.matches && el.matches(".sub-input")) {
      el.style.height = "auto";
      el.style.height = Math.min(el.scrollHeight, 180) + "px";
    }
  });

  document.addEventListener("focusout", function (e) {
    var desc = e.target.closest && e.target.closest(".panel-desc");
    if (!desc || !panel || !panel.contains(desc)) return;
    var edit = desc.querySelector(".panel-desc-edit");
    if (!edit || edit.hidden) return;
    if (e.relatedTarget && desc.contains(e.relatedTarget)) return;
    submitDesc(desc);
  });

  document.addEventListener("submit", function (e) {
    var form = e.target;
    if (!panel || !panel.contains(form)) return;
    if (form.hasAttribute("data-panel-hours")) {
      e.preventDefault();
      submitPanelHours(form);
    }
  });

  window.addEventListener("popstate", function (e) {
    if (e.state && e.state.updeskPanel) {
      baseURL = e.state.base || "/";
      depth = e.state.depth || 1;
      currentURL = e.state.updeskPanel;
      if (wide.matches) {
        loadPanel(currentURL, { focusPanel: false });
      } else {
        location.reload();
      }
    } else if (isOpen()) {
      hidePanel();
    }
  });

  document.addEventListener("updesk:swap", function () {
    linkifyFlashes();
    if (!isOpen()) return;
    var confirmBtn = document.querySelector('#main form button[name="anyway"]');
    if (confirmBtn && handleConfirmSwap(confirmBtn)) return;
    loadPanel(currentURL, { refresh: true });
  });

  linkifyFlashes();
})();
