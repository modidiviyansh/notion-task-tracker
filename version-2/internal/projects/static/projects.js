// Progressive enhancement for project details. Everything works without this.
(function () {
  "use strict";

  document.addEventListener("click", function (e) {
    var trigger = e.target.closest && e.target.closest("[data-proj-edit-trigger]");
    if (!trigger || e.target.closest("a")) return;
    var details = document.querySelector("#project-details .proj-edit");
    if (!details) return;
    details.open = true;
    var field = details.querySelector("textarea, input");
    if (field) field.focus();
  });

  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape") return;
    var details = e.target.closest && e.target.closest("#project-details .proj-edit");
    if (details && details.open) {
      details.open = false;
    }
  });
})();
