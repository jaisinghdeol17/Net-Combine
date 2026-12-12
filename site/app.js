// NetCombine website: picks the right download for this PC, shows the latest version,
// and copies the winget command. Works without JavaScript too (the button then defaults to Windows x64).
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

  // Detected platforms:
  //   win-x64, win-arm64, win-32  (Windows)
  //   android, ios, ipados, mac, chromeos, linux, other  (not Windows)
  function render(platform) {
    var link = document.getElementById("hero-download");
    var label = document.getElementById("hero-label");
    var note = document.getElementById("arch-note");
    if (!link || !label || !note) return;
    note.className = "";

    var notWindows = {
      android: "an Android device",
      ios: "an iPhone",
      ipados: "an iPad",
      mac: "a Mac",
      chromeos: "a Chromebook",
      linux: "Linux",
      other: "a device that isn't running Windows"
    };

    if (platform === "win-arm64") {
      link.href = DL + "NetCombine-Setup-arm64.exe";
      label.textContent = "Download for Windows ARM64";
      note.textContent = "Detected: Windows ARM64";
      markRecommended("arm64");
    } else if (platform === "win-x64") {
      link.href = DL + "NetCombine-Setup.exe";
      label.textContent = "Download for Windows x64";
      note.textContent = "Detected: Windows x64";
      markRecommended("x64");
    } else if (platform === "win-32") {
      link.href = "#download";
      link.classList.add("btn-disabled");
      label.textContent = "Not available for 32-bit Windows";
      note.textContent = "Detected: 32-bit Windows · NetCombine isn't supported on 32-bit Windows. It needs 64-bit Windows 10 or 11 (x64 or ARM64).";
      note.className = "warn";
      var info = document.getElementById("unsupported-32");
      if (info) info.hidden = false;
    } else {
      link.href = "#download";
      label.textContent = "Download for Windows";
      note.textContent = "Detected: " + (notWindows[platform] || notWindows.other) +
        " · NetCombine runs on Windows PCs (64-bit Windows 10 & 11). Open this page on your PC to download.";
      note.className = "warn";
    }
  }

  function detectNonWindows(ua) {
    if (/Android/i.test(ua)) return "android";
    if (/iPhone|iPod/i.test(ua)) return "ios";
    if (/iPad/i.test(ua) || (/Macintosh/i.test(ua) && navigator.maxTouchPoints > 1)) return "ipados";
    if (/Macintosh|Mac OS X/i.test(ua)) return "mac";
    if (/CrOS/i.test(ua)) return "chromeos";
    if (/Linux|X11/i.test(ua)) return "linux";
    return "other";
  }

  // 64-bit Windows browsers say "Win64", "WOW64" or "x64" in their user agent; a 32-bit
  // Windows browser says none of these.
  function windowsFromUA(ua) {
    if (/ARM64|aarch64/i.test(ua)) return "win-arm64";
    if (/Win64|WOW64|x64|amd64/i.test(ua)) return "win-x64";
    return "win-32";
  }

  var ua = navigator.userAgent || "";
  var uad = navigator.userAgentData;
  var isWindows = uad && uad.platform ? uad.platform === "Windows" : /Windows/i.test(ua);

  if (!isWindows) {
    render(detectNonWindows(ua));
  } else if (uad && uad.getHighEntropyValues) {
    // Chromium browsers (Edge, Chrome) report the real CPU architecture and bitness through
    // User-Agent Client Hints; their user agent string always says x64.
    uad.getHighEntropyValues(["architecture", "bitness"]).then(function (v) {
      if (v.architecture === "arm") render("win-arm64");
      else if (v.bitness === "32") render("win-32");
      else if (v.architecture === "x86") render("win-x64");
      else render(windowsFromUA(ua));
    }, function () { render(windowsFromUA(ua)); });
  } else {
    render(windowsFromUA(ua));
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
