// NetCombine website effects: scroll reveals, hero tilt, counters, card spotlight,
// and the interactive "See the difference" demo. Everything respects reduced motion.
(function () {
  "use strict";
  var reduce = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  var raf = window.requestAnimationFrame || function (f) { return setTimeout(function () { f(Date.now()); }, 16); };

  /* ---------- Nav shadow ---------- */
  var nav = document.querySelector(".nav");
  function onScrollNav() { if (nav) nav.classList.toggle("scrolled", window.scrollY > 8); }

  /* ---------- Hero screenshot tilt (flattens as you scroll) ---------- */
  var shot = document.getElementById("hero-shot");
  function onScrollTilt() {
    if (!shot || reduce) return;
    var r = shot.getBoundingClientRect();
    var vh = window.innerHeight || 800;
    var t = Math.min(1, Math.max(0, (vh - r.top) / (vh * 0.75))); // 0 when below fold, 1 when well in view
    var e = 1 - Math.pow(1 - t, 3);
    shot.style.setProperty("--tilt", (14 * (1 - e)).toFixed(2) + "deg");
    shot.style.setProperty("--sc", (0.94 + 0.06 * e).toFixed(3));
  }
  var ticking = false;
  window.addEventListener("scroll", function () {
    if (ticking) return;
    ticking = true;
    raf(function () { onScrollNav(); onScrollTilt(); ticking = false; });
  }, { passive: true });
  onScrollNav(); onScrollTilt();

  /* ---------- Reveal on scroll + counters ---------- */
  function countUp(el) {
    var target = parseFloat(el.getAttribute("data-count")) || 0;
    var dec = parseInt(el.getAttribute("data-dec") || "0", 10);
    var pre = el.getAttribute("data-prefix") || "";
    var suf = el.getAttribute("data-suffix") || "";
    if (reduce || target === 0) { el.textContent = pre + target.toFixed(dec) + suf; return; }
    var start = null, dur = 1400;
    function step(ts) {
      if (start === null) start = ts;
      var p = Math.min(1, (ts - start) / dur);
      var v = target * (1 - Math.pow(1 - p, 3));
      el.textContent = pre + v.toFixed(dec) + suf;
      if (p < 1) raf(step);
    }
    raf(step);
  }
  // Stagger siblings that reveal together.
  document.querySelectorAll(".grid, .dl-grid, .steps-row").forEach(function (g) {
    Array.prototype.forEach.call(g.children, function (c, i) { c.style.setProperty("--d", (i * 0.08) + "s"); });
  });
  var revealEls = document.querySelectorAll(".reveal");
  if ("IntersectionObserver" in window && !reduce) {
    var io = new IntersectionObserver(function (entries) {
      entries.forEach(function (en) {
        if (!en.isIntersecting) return;
        en.target.classList.add("in");
        en.target.querySelectorAll("[data-count]").forEach(countUp);
        io.unobserve(en.target);
      });
    }, { threshold: 0.12, rootMargin: "0px 0px -40px 0px" });
    revealEls.forEach(function (el) { io.observe(el); });
  } else {
    revealEls.forEach(function (el) { el.classList.add("in"); });
    document.querySelectorAll("[data-count]").forEach(countUp);
  }

  /* ---------- Card spotlight follows the cursor ---------- */
  document.querySelectorAll(".card, .dl-card").forEach(function (card) {
    card.addEventListener("pointermove", function (e) {
      var r = card.getBoundingClientRect();
      card.style.setProperty("--mx", (e.clientX - r.left) + "px");
      card.style.setProperty("--my", (e.clientY - r.top) + "px");
    });
  });

  /* ---------- Interactive demo ---------- */
  var rows = document.querySelectorAll(".link-row");
  if (!rows.length) return;

  var COLORS = { eth: "#38bdf8", wifi: "#22c55e", phone: "#a78bfa" };
  var links = {};
  rows.forEach(function (row) {
    var id = row.getAttribute("data-link");
    links[id] = {
      row: row,
      on: row.querySelector("input[type=checkbox]"),
      range: row.querySelector("input[type=range]"),
      out: row.querySelector("output"),
      node: document.querySelector(".n-" + id),
      path: document.getElementById("p-" + id)
    };
  });
  var outPath = document.getElementById("p-out");
  var single = document.getElementById("d-single");
  var combined = document.getElementById("d-combined");
  var mult = document.getElementById("d-mult");

  // NetCombine balances per connection; downloads that open several connections reach
  // close to the sum of the links. 92% models the small overhead of sharing the work.
  var EFFICIENCY = 0.92;

  function fmt(mbps) {
    return mbps >= 1000 ? (mbps / 1000).toFixed(2).replace(/\.?0+$/, "") + " Gbps" : Math.round(mbps) + " Mbps";
  }
  function speeds() {
    var active = [], best = 0, sum = 0;
    Object.keys(links).forEach(function (id) {
      var l = links[id];
      if (!l.on.checked) return;
      var v = +l.range.value;
      active.push(id);
      sum += v;
      if (v > best) best = v;
    });
    var comb = active.length > 1 ? Math.max(best, sum * EFFICIENCY) : best;
    return { best: best, comb: comb, active: active };
  }

  var lastMult = "";
  function update() {
    Object.keys(links).forEach(function (id) {
      var l = links[id];
      var pct = (l.range.value - l.range.min) / (l.range.max - l.range.min) * 100;
      l.range.style.setProperty("--p", pct + "%");
      l.out.textContent = fmt(+l.range.value);
      l.row.classList.toggle("off", !l.on.checked);
      if (l.node) l.node.classList.toggle("off", !l.on.checked);
      if (l.path) l.path.style.stroke = l.on.checked ? COLORS[id] + "55" : "";
    });
    var s = speeds();
    single.textContent = s.best ? fmt(s.best) : "—";
    combined.textContent = s.comb ? fmt(s.comb) : "—";
    var m = s.best ? (s.comb / s.best).toFixed(1) + "×" : "—";
    mult.textContent = m;
    if (m !== lastMult && !reduce) {
      mult.classList.add("pop");
      setTimeout(function () { mult.classList.remove("pop"); }, 180);
    }
    lastMult = m;
    resetRace();
  }
  Object.keys(links).forEach(function (id) {
    links[id].range.addEventListener("input", update);
    links[id].on.addEventListener("change", update);
  });

  var PRESETS = {
    "wifi-phone": { eth: [false, 100], wifi: [true, 80], phone: [true, 60] },
    "eth-wifi": { eth: [true, 300], wifi: [true, 150], phone: [false, 60] },
    "all": { eth: [true, 200], wifi: [true, 120], phone: [true, 80] }
  };
  document.querySelectorAll("[data-preset]").forEach(function (chip) {
    chip.addEventListener("click", function () {
      var p = PRESETS[chip.getAttribute("data-preset")];
      Object.keys(p).forEach(function (id) {
        links[id].on.checked = p[id][0];
        links[id].range.value = p[id][1];
      });
      document.querySelectorAll("[data-preset]").forEach(function (c) { c.classList.toggle("on", c === chip); });
      update();
    });
  });

  /* Packets flowing along the wires, rate proportional to each link's speed. */
  var svg = document.getElementById("flow-svg");
  var layer = document.getElementById("packets");
  var NS = "http://www.w3.org/2000/svg";
  var packets = [];
  var acc = { eth: 0, wifi: 0, phone: 0 };
  var visible = true, lastTs = 0;

  function spawn(id, path, color, speed, r) {
    var c = document.createElementNS(NS, "circle");
    c.setAttribute("r", r);
    c.setAttribute("fill", color);
    layer.appendChild(c);
    packets.push({ el: c, path: path, len: path.getTotalLength(), t: 0, speed: speed, id: id });
  }

  function frame(ts) {
    var dt = lastTs ? Math.min(0.05, (ts - lastTs) / 1000) : 0;
    lastTs = ts;
    if (visible && dt > 0) {
      Object.keys(links).forEach(function (id) {
        var l = links[id];
        if (!l.on.checked) return;
        acc[id] += dt * (2 + (+l.range.value) / 40); // packets per second
        while (acc[id] >= 1) {
          acc[id] -= 1;
          spawn(id, l.path, COLORS[id], 0.9, 3.2);
        }
      });
      for (var i = packets.length - 1; i >= 0; i--) {
        var p = packets[i];
        p.t += dt * p.speed;
        if (p.t >= 1) {
          // Reached the hub: continue down the shared line to the PC.
          if (p.path !== outPath) {
            p.path = outPath; p.len = outPath.getTotalLength(); p.t = 0; p.speed = 1.6;
          } else {
            p.el.remove(); packets.splice(i, 1); continue;
          }
        }
        var pt = p.path.getPointAtLength(p.t * p.len);
        p.el.setAttribute("cx", pt.x.toFixed(1));
        p.el.setAttribute("cy", pt.y.toFixed(1));
      }
      if (packets.length > 260) { packets.splice(0, 40).forEach(function (p) { p.el.remove(); }); }
    }
    raf(frame);
  }
  if (svg && layer && !reduce) {
    if ("IntersectionObserver" in window) {
      new IntersectionObserver(function (en) { visible = en[0].isIntersecting; lastTs = 0; }).observe(svg);
    }
    document.addEventListener("visibilitychange", function () { lastTs = 0; });
    raf(frame);
  }

  /* Download race */
  var goBtn = document.getElementById("race-go");
  var sizeSel = document.getElementById("race-size");
  var barS = document.getElementById("r-single"), barC = document.getElementById("r-comb");
  var tS = document.getElementById("r-single-t"), tC = document.getElementById("r-comb-t");
  var raceId = 0;

  function dur(sec) {
    if (!isFinite(sec)) return "—";
    if (sec < 60) return Math.round(sec) + " s";
    var m = Math.floor(sec / 60), s = Math.round(sec % 60);
    if (m < 60) return m + " min" + (s ? " " + s + " s" : "");
    var h = Math.floor(m / 60);
    return h + " h " + (m % 60) + " min";
  }
  function resetRace() {
    raceId++;
    barS.style.width = "0"; barC.style.width = "0";
    var sp = speeds(), gb = +sizeSel.value;
    var bits = gb * 8000; // megabits
    tS.textContent = sp.best ? dur(bits / sp.best) : "—";
    tC.textContent = sp.comb ? dur(bits / sp.comb) : "—";
    goBtn.textContent = "▶ Start race";
  }
  sizeSel.addEventListener("change", resetRace);
  goBtn.addEventListener("click", function () {
    var sp = speeds();
    if (!sp.best) return;
    var id = ++raceId;
    var gb = +sizeSel.value, bits = gb * 8000;
    var realS = bits / sp.best, realC = bits / sp.comb;
    var animS = 7000; // the slower lane takes 7 s on screen
    var animC = animS * (realC / realS);
    goBtn.textContent = "↻ Race again";
    var start = null;
    function step(ts) {
      if (id !== raceId) return;
      if (start === null) start = ts;
      var el = ts - start;
      var ps = Math.min(1, el / animS), pc = Math.min(1, el / animC);
      barS.style.width = (ps * 100).toFixed(2) + "%";
      barC.style.width = (pc * 100).toFixed(2) + "%";
      tS.textContent = ps < 1 ? (ps * gb).toFixed(1) + " / " + gb + " GB" : "Done in " + dur(realS);
      tC.textContent = pc < 1 ? (pc * gb).toFixed(1) + " / " + gb + " GB" : "Done in " + dur(realC) + " · " + (realS / realC).toFixed(1) + "× faster";
      if (ps < 1) raf(step);
    }
    if (reduce) {
      barS.style.width = barC.style.width = "100%";
      tS.textContent = "Done in " + dur(realS);
      tC.textContent = "Done in " + dur(realC) + " · " + (realS / realC).toFixed(1) + "× faster";
      return;
    }
    raf(step);
  });

  update();
})();
