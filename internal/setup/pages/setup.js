// The setup pages' one script. It powers the buttons that need a script,
// found by their attributes, so that no page has script of its own. Every
// page works without it, and then lacks only those buttons.
//
// - An element with data-needs-script is drawn hidden, and shown here.
// - A button with data-copy="<id>" copies the text of that element.
// - A button with data-show="<id>" shows or hides what is typed in that box.
//
// It sends nothing anywhere.
"use strict";

(function () {
  var canCopy = !!(navigator.clipboard && navigator.clipboard.writeText);

  // Show what needs the script. A Copy button stays hidden where the
  // browser offers no clipboard, which needs HTTPS or localhost.
  document.querySelectorAll("[data-needs-script]").forEach(function (el) {
    if (el.hasAttribute("data-copy") && !canCopy) {
      return;
    }
    el.hidden = false;
  });

  // The text an element holds: a box's value, or else its text.
  function textOf(el) {
    if (el.tagName === "TEXTAREA" || el.tagName === "INPUT") {
      return el.value;
    }
    return el.textContent;
  }

  // Copy: the button reads "Copied" for two seconds.
  document.querySelectorAll("button[data-copy]").forEach(function (button) {
    var label = button.textContent;
    var timer;
    function say(text) {
      button.textContent = text;
      clearTimeout(timer);
      timer = setTimeout(function () {
        button.textContent = label;
      }, 2000);
    }
    button.addEventListener("click", function () {
      var el = document.getElementById(button.getAttribute("data-copy"));
      if (!el || !canCopy) {
        return;
      }
      navigator.clipboard.writeText(textOf(el)).then(
        function () {
          say("Copied");
        },
        function () {
          say("Not copied");
        }
      );
    });
  });

  // Show: the box switches between hidden and shown text, and the button
  // between "Show" and "Hide".
  document.querySelectorAll("button[data-show]").forEach(function (button) {
    button.addEventListener("click", function () {
      var box = document.getElementById(button.getAttribute("data-show"));
      if (!box) {
        return;
      }
      var show = box.type === "password";
      box.type = show ? "text" : "password";
      button.textContent = show ? "Hide" : "Show";
    });
  });
})();
