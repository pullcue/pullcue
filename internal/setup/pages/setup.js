// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

// The setup pages' one script. It powers the buttons that need a script,
// found by their attributes, so that no page has script of its own. Every
// page works without it, and then lacks only those buttons, and Download in
// Safari on an iPhone.
//
// - An element with data-needs-script is drawn hidden, and shown here.
// - A button with data-copy="<id>" copies the text of that element.
// - A button with data-show="<id>" shows or hides what is typed in that box.
// - A box with data-clear is emptied when the browser leaves the page.
// - A page with a form with data-reload is emptied when the browser leaves
//   it, and loaded again when the browser shows it as it was left.
// - A download link to a data: address, as a block of secrets has, gets a
//   blob: address with the same bytes.
// - A button with data-make-secret="<id>" makes a random secret, once, shows
//   it in that element and puts it in the box that data-fill names.
// - A link with data-generate downloads the GitHub App's block of secrets,
//   made from the boxes of the page that registers the app by hand.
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

  // Download: Safari on an iPhone does not save a file from a data: address.
  // It does from a blob: address, which lasts as long as the page that made
  // it, also while the browser keeps that page for Back.
  function blobAddress(content) {
    return URL.createObjectURL(new Blob([content], { type: "text/plain;charset=utf-8" }));
  }
  document.querySelectorAll('a[download][href^="data:"]').forEach(function (link) {
    var bytes = atob(link.getAttribute("href").split(",")[1]);
    link.href = blobAddress(
      Uint8Array.from(bytes, function (c) {
        return c.charCodeAt(0);
      })
    );
  });

  // Clear: a browser may keep the page as it was left, with what was typed,
  // and show it again when someone goes back. The event comes after a form
  // has taken its values, so the form is still sent whole.
  window.addEventListener("pagehide", function () {
    document.querySelectorAll("input[data-clear]").forEach(function (box) {
      box.value = "";
    });
  });

  // Reload: a block of secrets is part of its page, so a page kept as it was
  // left would show the block again after "I have saved it". The page is
  // emptied as it is left, with the address of its download, and loaded again
  // when it comes back, and then shows what PullCue still holds. For the
  // answer to a form, the browser asks first whether to send it again.
  var emptied = false;
  window.addEventListener("pagehide", function () {
    if (document.querySelector("form[data-reload]")) {
      document.querySelectorAll('a[href^="blob:"]').forEach(function (link) {
        URL.revokeObjectURL(link.href);
      });
      document.querySelector("main").replaceChildren();
      emptied = true;
    }
  });
  window.addEventListener("pageshow", function (event) {
    if (event.persisted && emptied) {
      history.go(0);
    }
  });

  // Make a secret: 32 random bytes as 64 characters of 0-9 and a-f, as
  // "openssl rand -hex 32" prints. The button goes once it is clicked, so that
  // the page never replaces a secret that GitHub may have by now. The box is
  // told of its new value, as if it had been typed.
  document.querySelectorAll("button[data-make-secret]").forEach(function (button) {
    button.addEventListener("click", function () {
      var shown = document.getElementById(button.getAttribute("data-make-secret"));
      var box = document.getElementById(button.getAttribute("data-fill"));
      var secret = Array.from(crypto.getRandomValues(new Uint8Array(32)), function (b) {
        return b.toString(16).padStart(2, "0");
      }).join("");
      shown.textContent = secret;
      box.value = secret;
      box.dispatchEvent(new Event("input"));
      document.getElementById(shown.id + "-made").hidden = false;
      button.hidden = true;
    });
  });

  // Generate env file: the block of five lines, as the server writes a
  // block. The boxes have the variables' names as their IDs, and are listed
  // here in the block's order, each with what a good value looks like. The
  // private key's box chooses a file, which goes into the block
  // base64-encoded. Each box is checked as it changes, and shows a tick when
  // its value looks right or a warning when it does not. The warnings never
  // block: the link downloads the block once all five are filled.
  var download = document.querySelector("a[data-generate]");
  if (download) {
    var fields = [
      { name: "PULLCUE_GITHUB_APP_ID", good: /^[0-9]+$/ },
      { name: "PULLCUE_GITHUB_CLIENT_ID", good: /^Iv/ },
      { name: "PULLCUE_GITHUB_CLIENT_SECRET", good: /^.{40}$/ },
      { name: "PULLCUE_GITHUB_PRIVATE_KEY", good: /^\s*-----BEGIN (RSA )?PRIVATE KEY-----/, file: true },
      { name: "PULLCUE_GITHUB_WEBHOOK_SECRET", good: /^[0-9a-f]{64}$/ }
    ];
    // The chosen key file, base64-encoded whole for the block, and its
    // start as text for the check. reads counts the files chosen, so that
    // only the last one read is used.
    var keyBox = null;
    var keyBase64 = "";
    var keyStart = "";
    var reads = 0;

    var update = function () {
      var block = "";
      var filled = 0;
      fields.forEach(function (field) {
        var value = field.file ? keyBase64 : document.getElementById(field.name).value.trim();
        var good = field.good.test(field.file ? keyStart : value);
        var ok = document.getElementById(field.name + "-ok");
        var warn = document.getElementById(field.name + "-warn");
        ok.hidden = !(value && good);
        if (warn) {
          warn.hidden = !(value && !good);
        }
        if (value) {
          filled++;
        }
        block += field.name + "=" + value + "\n";
      });
      if (download.href) {
        URL.revokeObjectURL(download.href);
        download.removeAttribute("href");
      }
      if (filled === fields.length) {
        download.href = blobAddress(block);
      }
    };

    // Read the chosen key file as a data: address, whose part after the
    // comma is the file in base64, as the server encodes a key.
    var readKey = function () {
      var file = keyBox.files && keyBox.files[0];
      var n = ++reads;
      keyBase64 = "";
      keyStart = "";
      update();
      if (!file) {
        return;
      }
      var reader = new FileReader();
      reader.onload = function () {
        if (n !== reads) {
          return;
        }
        var result = String(reader.result);
        var comma = result.indexOf(",");
        keyBase64 = comma < 0 ? "" : result.slice(comma + 1);
        try {
          keyStart = atob(keyBase64.slice(0, 96));
        } catch (e) {
          keyStart = "";
        }
        update();
      };
      reader.readAsDataURL(file);
    };

    fields.forEach(function (field) {
      var box = document.getElementById(field.name);
      if (field.file) {
        keyBox = box;
        box.addEventListener("change", readKey);
      } else {
        box.addEventListener("input", update);
      }
    });
    // A browser may keep what was typed or chosen when the page is
    // reloaded, so start from what the boxes hold.
    readKey();
  }
})();
