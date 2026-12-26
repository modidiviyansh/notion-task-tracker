// The diary guard: warn before leaving what is typed and not saved. Every page
// works without this.
(function () {
  "use strict";
  if (!document.querySelector("form.diary")) return;

  var leaving = false;

  function changed(el) {
    if (el.type === "hidden" || el.name === "add_task") return false;
    if (el.type === "checkbox") return el.checked !== el.defaultChecked;
    if (el.tagName === "SELECT") {
      var options = Array.prototype.slice.call(el.options);
      if (!options.some(function (o) { return o.defaultSelected; })) return el.selectedIndex > 0;
      return options.some(function (o) { return o.selected !== o.defaultSelected; });
    }
    return el.value !== el.defaultValue;
  }

  // Looked up each time: the task panel can replace the page under us.
  function unsaved() {
    var form = document.querySelector("form.diary");
    if (!form) return false;
    if (form.hasAttribute("data-unsaved")) return true;
    return Array.prototype.some.call(form.querySelectorAll("input, textarea, select"), changed);
  }

  window.addEventListener("beforeunload", function (e) {
    if (!leaving && unsaved()) {
      e.preventDefault();
      e.returnValue = "";
    }
  });

  // Every button of the diary sends the whole form, so nothing is lost by it.
  document.addEventListener("submit", function (e) {
    if (!e.defaultPrevented && e.target.matches && e.target.matches("form.diary")) leaving = true;
  });
  window.addEventListener("pageshow", function () { leaving = false; });
})();
