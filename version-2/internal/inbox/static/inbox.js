// Mark an inbox item read when its link is opened, using POST.
(function () {
  "use strict";

  function markRowRead(row, readForm) {
    if (!row) return;
    row.classList.remove("is-unread");
    if (readForm) readForm.remove();
    if (!document.querySelector(".inbox-row.is-unread")) {
      var readAll = document.querySelector('form[action="/inbox/read-all"]');
      if (readAll) readAll.remove();
    }
    var bell = document.querySelector(".toolbar .bell");
    var badge = bell && bell.querySelector(".bell-count");
    if (badge && /^[1-9][0-9]*$/.test(badge.textContent.trim())) {
      var n = parseInt(badge.textContent.trim(), 10);
      if (n > 1) {
        badge.textContent = String(n - 1);
        bell.setAttribute("aria-label", "Inbox (" + (n - 1) + " unread)");
      } else {
        badge.remove();
        bell.classList.remove("has-unread");
        bell.setAttribute("aria-label", "Inbox");
      }
    }
  }

  function postRead(readForm) {
    return fetch(readForm.getAttribute("action"), {
      method: "POST",
      body: new URLSearchParams(new FormData(readForm)),
      headers: { Accept: "text/html" },
      keepalive: true
    });
  }

  function unreadTarget(target) {
    var link = target && target.closest && target.closest(".inbox-row.is-unread .inbox-text a[href]");
    if (!link) return null;
    var row = link.closest(".inbox-row.is-unread");
    var readForm = row && row.querySelector('form[action$="/read"]');
    if (!readForm) return null;
    return { link: link, row: row, readForm: readForm };
  }

  document.addEventListener("click", function (e) {
    var hit = unreadTarget(e.target);
    if (!hit) return;
    if (e.defaultPrevented || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) {
      if (e.button === 0 || e.ctrlKey || e.metaKey || e.shiftKey) {
        postRead(hit.readForm).catch(function () {});
        markRowRead(hit.row, hit.readForm);
      }
      return;
    }
    e.preventDefault();
    postRead(hit.readForm)
      .catch(function () {})
      .then(function () { location.assign(hit.link.href); });
  });

  document.addEventListener("auxclick", function (e) {
    if (e.button !== 1) return;
    var hit = unreadTarget(e.target);
    if (!hit) return;
    postRead(hit.readForm).catch(function () {});
    markRowRead(hit.row, hit.readForm);
  });
})();
