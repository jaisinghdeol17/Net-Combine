// NetCombine website: picks the right download for this PC, shows the latest version,
// and copies the winget command. Works without JavaScript too (defaults to Windows x64).
(function () {
  "use strict";
  var REPO = "jaisinghdeol17/Net-Combine";
  var DL = "https://github.com/" + REPO + "/releases/latest/download/";

  function markRecommended(arch) {
    var card = document.getElementById(arch === "arm64" ? "card-arm64" : "card-x64");
    if (!card) return;
    card.classList.add("recommended");
    var badge = document.createElement("span");
    badge.className = "detected";
    badge.textContent = "✓ Recommended for this PC";
    card.insertBefore(badge, card.firstChild);
  }

  function setHero(arch, isWindows) {
    var link = document.getElementById("hero-download");
    var label = document.getElementById("hero-label");
    var note = document.getElementById("arch-note");
    if (!link || !label || !note) return;
    if (!isWindows) {
      label.textContent = "Download for Windows";
      note.textContent = "Windows 10 & 11 · x64 and ARM64";
      return;
    }
    if (arch === "arm64") {
      link.href = DL + "NetCombine-Setup-arm64.exe";
      label.textContent = "Download for Windows ARM64";
      note.textContent = "Detected Windows ARM64";
    } else {
      link.href = DL + "NetCombine-Setup.exe";
      label.textContent = "Download for Windows x64";
      note.textContent = arch === "x64" ? "Detected Windows x64 (Intel/AMD)" : "For Windows x64 (Intel/AMD)";
    }
    markRecommended(arch);
  }

  // Chromium browsers (Edge, Chrome) expose the CPU architecture via User-Agent Client Hints.
  var isWindows = /Windows/i.test(navigator.userAgent);
  var uad = navigator.userAgentData;
  if (isWindows && uad && uad.getHighEntropyValues) {
    uad.getHighEntropyValues(["architecture", "bitness"]).then(function (v) {
      setHero(v.architecture === "arm" ? "arm64" : "x64", true);
    }, function () { setHero("unknown", true); });
  } else {
    setHero("unknown", isWindows);
  }

  // Show the latest release version (falls back silently if the GitHub API is unavailable).
  fetch("https://api.github.com/repos/" + REPO + "/releases/latest", { headers: { Accept: "application/vnd.github+json" } })
    .then(function (r) { return r.ok ? r.json() : null; })
    .then(function (rel) {
      if (rel && rel.tag_name) {
        var el = document.getElementById("version");
        if (el) el.textContent = "Version " + rel.tag_name.replace(/^v/, "");
      }
    })
    .catch(function () {});

  // Copy buttons.
  document.querySelectorAll("[data-copy]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var text = btn.getAttribute("data-copy");
      var done = function () {
        btn.textContent = "Copied!";
        setTimeout(function () { btn.textContent = "Copy"; }, 1600);
      };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(done, function () {});
      } else {
        var ta = document.createElement("textarea");
        ta.value = text;
        document.body.appendChild(ta);
        ta.select();
        try { document.execCommand("copy"); done(); } catch (e) {}
        document.body.removeChild(ta);
      }
    });
  });
})();
