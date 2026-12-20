"use strict";
// State lives in the URL hash so a comparison can be shared:
// #q=text&p=You:usc.classic,wellpass.wellpass;Anna:wellhub.gold
(function () {
  const PAGE = 100;
  const SHORT = { usc: "USC", wellpass: "Wellpass", wellhub: "Wellhub", epassi: "Epassi", classpass: "ClassPass" };
  const markers = new Map(); // venue -> Leaflet marker, for "show on map"
  let data = null;
  let state = { q: "", people: [{ name: "You", passes: [] }] };
  let shown = PAGE;
  let cityNames = {};
  let map = null, layer = null, lastFit = null;
  // Same breakpoint as style.css: below it the map and the list take turns.
  const desktop = matchMedia("(min-width: 900px) and (min-height: 560px)");
  const canHover = matchMedia("(hover: hover)").matches;

  const $ = (s) => document.querySelector(s);
  const el = (tag, attrs, ...kids) => {
    const n = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (k === "class") n.className = v;
      else if (k === "text") n.textContent = v;
      else n.setAttribute(k, v);
    }
    for (const kid of kids) if (kid != null) n.append(kid);
    return n;
  };
  const safeUrl = (u) => (typeof u === "string" && /^https:\/\//.test(u) ? u : null);

  // ---- state <-> hash -------------------------------------------------------
  function readHash() {
    const h = new URLSearchParams(location.hash.slice(1));
    state.q = h.get("q") || "";
    // URL hash > page preset (comparison pages) > last visit.
    const preset = document.body.dataset.preset || "";
    if (!h.get("q") && document.body.dataset.q && !h.get("p")) state.q = document.body.dataset.q;
    const p = h.get("p") || preset;
    if (p) {
      state.people = p.split(";").map((chunk, i) => {
        const [name, passes] = chunk.includes(":") ? chunk.split(":") : [chunk, ""];
        return { name: name || (i ? "Friend " + i : "You"), passes: (passes || "").split(",").filter(Boolean).slice(0, 1) };
      });
    } else {
      try {
        const saved = JSON.parse(localStorage.getItem("gympass-people") || "null");
        if (Array.isArray(saved) && saved.length) state.people = saved.map((p) => ({ ...p, passes: (p.passes || []).slice(0, 1) }));
      } catch (e) { /* ignore */ }
    }
  }
  function writeHash() {
    const clean = (s) => s.replace(/[;:,&=#]/g, " ").trim();
    const h = new URLSearchParams();
    if (state.q) h.set("q", state.q);
    h.set("p", state.people.map((p) => clean(p.name) + ":" + p.passes.join(",")).join(";"));
    history.replaceState(null, "", "#" + h.toString());
    try { localStorage.setItem("gympass-people", JSON.stringify(state.people)); } catch (e) { /* ignore */ }
  }

  // ---- passes ----------------------------------------------------------------
  // "EGYM Wellpass" instead of "EGYM Wellpass Wellpass".
  const planLabel = (p, plan) => (p.name.toLowerCase().includes(plan.name.toLowerCase()) ? p.name : p.name + " " + plan.name);
  function passInfo(id) {
    const [prov, plan] = id.split(".");
    const p = data.providers[prov];
    if (!p) return null;
    const idx = p.plans.findIndex((x) => x.key === plan);
    if (idx < 0) return null;
    return { prov, idx, label: planLabel(p, p.plans[idx]) };
  }
  // Which of this person's passes get them into venue v (labels).
  function accessFor(person, v) {
    const out = [];
    for (const id of person.passes) {
      const pi = passInfo(id);
      if (!pi) continue;
      const e = v.p[pi.prov];
      if (e && (e.m >> pi.idx) & 1) out.push(pi);
    }
    return out;
  }

  // ---- rendering: controls ----------------------------------------------------
  function passSelect(value) {
    const s = el("select", { "aria-label": "Membership" });
    s.append(el("option", { value: "", text: "Choose a membership…" }));
    for (const [key, p] of Object.entries(data.providers)) {
      const g = el("optgroup", { label: p.name + (p.access === "employer" ? " (employer)" : "") });
      for (const plan of p.plans) {
        const o = el("option", { value: key + "." + plan.key, text: planLabel(p, plan) });
        g.append(o);
      }
      s.append(g);
    }
    s.value = value || "";
    return s;
  }

  function renderPeople() {
    const box = $("#people");
    box.textContent = "";
    state.people.forEach((person, pi) => {
      const node = $("#person-tpl").content.firstElementChild.cloneNode(true);
      const name = node.querySelector(".pname");
      name.value = person.name;
      name.addEventListener("input", () => { person.name = name.value || "?"; update(false); });
      const rm = node.querySelector(".remove-person");
      if (pi === 0) rm.remove();
      else rm.addEventListener("click", () => { state.people.splice(pi, 1); renderPeople(); update(); });
      // One membership per person.
      const sel = passSelect(person.passes[0] || "");
      sel.setAttribute("aria-label", "Membership of " + person.name);
      sel.addEventListener("change", () => { person.passes = sel.value ? [sel.value] : []; update(); });
      node.querySelector(".pass").append(sel);
      box.append(node);
    });
  }

  function renderFilters() {
    const q = $("#q");
    q.value = state.q;
    let t = null;
    q.addEventListener("input", () => { clearTimeout(t); t = setTimeout(() => { state.q = q.value.trim(); update(); }, 150); });
  }

  function renderSources() {
    const only = (p) => (p.cities ? ", only " + p.cities.map((c) => cityNames[c] || c).join(" and ") : "");
    const parts = Object.values(data.providers).map((p) => `${p.name}: ${p.count.toLocaleString()} studios (${p.scraped_at.slice(0, 10)}${only(p)})`);
    const s = data.stats || {};
    $("#sources").textContent = "Sources: " + parts.join(" · ") +
      (s.multi_provider_venues ? ` · ${s.multi_provider_venues.toLocaleString()} studios matched across providers` : "");
  }

  // ---- filtering + results ------------------------------------------------------
  function filtered() {
    const active = state.people.filter((p) => p.passes.some((id) => passInfo(id)));
    const words = state.q.toLowerCase().split(/\s+/).filter(Boolean);
    const res = [];
    for (const v of data.venues) {
      if (words.length) {
        const hay = (v.n + " " + (v.a || "") + " " + (cityNames[v.c] || "") + " " + Object.values(v.p).map((e) => e.n || "").join(" ")).toLowerCase();
        if (!words.every((w) => hay.includes(w))) continue;
      }
      const access = active.map((p) => accessFor(p, v));
      if (active.length && access.some((a) => !a.length)) continue;
      res.push({ v, access, people: active });
    }
    return { res, active };
  }

  function venueItem({ v, access, people }) {
    const li = el("li", { class: "venue" });
    li.append(el("h3", { text: v.n }));
    const where = [v.a, v.a && v.a.includes(cityNames[v.c]) ? null : cityNames[v.c]].filter(Boolean).join(" · ");
    if (where) li.append(el("p", { class: "addr", text: where }));
    if (v.k) li.append(el("p", { class: "cats", text: v.k.map((k) => data.categories[k] || k).join(" · ") }));
    const badges = el("div", { class: "badges" });
    for (const [prov, e] of Object.entries(v.p)) {
      const p = data.providers[prov];
      if (!p) continue;
      const low = p.plans.findIndex((_, i) => (e.m >> i) & 1);
      const plusOnly = prov === "wellpass" && e.m === 2;
      let text = SHORT[prov] || p.name;
      if (prov === "usc" || prov === "wellhub") text += " " + p.plans[low].name + (low < p.plans.length - 1 ? "+" : "");
      if (prov === "wellpass") text += plusOnly ? " Plus1 only" : (e.m & 2 ? " + Plus1" : "");
      const url = safeUrl(e.u);
      const b = el(url ? "a" : "span", { class: "badge", text, title: (e.n ? "Listed as: " + e.n : p.name) + (url ? " (opens " + p.name + ")" : "") });
      if (url) { b.setAttribute("href", url); b.setAttribute("target", "_blank"); b.setAttribute("rel", "noopener"); }
      badges.append(b);
    }
    li.append(badges);
    li.addEventListener("click", (ev) => {
      if (ev.target.closest("a")) return;
      const m = markers.get(v);
      if (!m || !map) return;
      if (!desktop.matches) {
        setView("map");
        $(".results").scrollIntoView({ block: "start" });
        map.invalidateSize();
        map.setView(m.getLatLng(), Math.max(map.getZoom(), 15), { animate: false });
      } else map.flyTo(m.getLatLng(), Math.max(map.getZoom(), 15), { duration: 0.6 });
      m.openPopup();
    });
    return li;
  }

  function renderResults(resetPaging) {
    if (resetPaging) shown = PAGE;
    const { res, active } = filtered();
    let head;
    if (!active.length) head = "studios in 15 cities. Add a membership to filter.";
    else if (active.length === 1) head = `studios for ${active[0].name}`;
    else head = `studios where ${active.map((p) => p.name).join(" & ")} can all train`;
    $("#count-num").textContent = res.length.toLocaleString();
    $("#count").textContent = head;

    const list = $("#list");
    list.textContent = "";
    if (!res.length) list.append(el("li", { class: "empty", text: "No studio fits everyone. Try a higher plan, add a second membership, or clear the search." }));
    res.slice(0, shown).forEach((r) => list.append(venueItem(r)));
    $("#more").hidden = res.length <= shown;
    $("#more").textContent = `Show more (${(res.length - shown).toLocaleString()} left)`;
    renderMap(res);
  }

  function renderMap(res) {
    if (typeof L === "undefined") return;
    if (!map) {
      map = L.map("map", { preferCanvas: true });
      L.tileLayer("https://tile.openstreetmap.org/{z}/{x}/{y}.png", {
        maxZoom: 19,
        attribution: '&copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>',
      }).addTo(map);
      layer = L.layerGroup().addTo(map);
      const legend = L.control({ position: "bottomleft" });
      legend.onAdd = () => el("div", { class: "legend" },
        el("span", { class: "dot volt" }), "On several platforms", el("span", { class: "dot ink" }), "On one platform");
      legend.addTo(map);
      // Keep the tiles filling the box when the layout changes size.
      if (window.ResizeObserver) new ResizeObserver(() => map.invalidateSize()).observe(document.getElementById("map"));
    }
    layer.clearLayers();
    markers.clear();
    const pts = [];
    for (const r of res) {
      const provs = Object.keys(r.v.p);
      const m = L.circleMarker([r.v.lat, r.v.lng], {
        radius: res.length > 1500 ? 4 : 7, weight: res.length > 1500 ? 1 : 2, color: provs.length > 1 ? "#111" : "#fff", fillOpacity: 1,
        fillColor: provs.length > 1 ? "#d7ff00" : "#111",
      });
      m.bindPopup(() => venueItem(r));
      if (canHover) m.bindTooltip(r.v.n);
      markers.set(r.v, m);
      layer.addLayer(m);
      pts.push([r.v.lat, r.v.lng]);
    }
    // Zoom to the matches whenever the result set changes (not on every name edit).
    const sig = pts.length + ":" + (res[0] ? res[0].v.n : "");
    if (pts.length && sig !== lastFit) {
      // Mostly one city (a city page or a search for it): zoom to that city, ignore outliers.
      const byCity = {};
      res.forEach((r) => { byCity[r.v.c] = (byCity[r.v.c] || 0) + 1; });
      const [top, n] = Object.entries(byCity).sort((a, b) => b[1] - a[1])[0];
      const fit = n >= 0.8 * res.length ? res.filter((r) => r.v.c === top).map((r) => [r.v.lat, r.v.lng]) : pts;
      map.fitBounds(fit, { padding: [24, 24], maxZoom: 15 });
    }
    else if (!pts.length && !lastFit) map.setView([51.2, 10.4], 6);
    lastFit = sig;
  }

  function update(resetPaging = true) {
    writeHash();
    renderResults(resetPaging);
  }

  // Phones: map or list.
  function setView(view) {
    $(".results").dataset.view = view;
    document.querySelectorAll(".view-toggle button").forEach((b) => b.setAttribute("aria-pressed", String(b.dataset.view === view)));
    if (view === "map" && map) map.invalidateSize();
  }
  document.querySelectorAll(".view-toggle button").forEach((b) => b.addEventListener("click", () => {
    setView(b.dataset.view);
    // Start the other view at its top, not somewhere in the long list.
    if ($(".results").getBoundingClientRect().top < 0) $(".results").scrollIntoView({ block: "start" });
  }));

  // ---- boot ----------------------------------------------------------------------
  $("#more").addEventListener("click", () => { shown += PAGE; renderResults(false); });
  $("#add-person").addEventListener("click", () => {
    state.people.push({ name: "Friend " + state.people.length, passes: [] });
    renderPeople(); update();
    const names = document.querySelectorAll(".pname");
    names[names.length - 1].select();
  });
  $("#share").addEventListener("click", async () => {
    writeHash();
    try { await navigator.clipboard.writeText(location.href); $("#share-msg").textContent = "Link copied."; }
    catch (e) { $("#share-msg").textContent = "Copy the address bar to share."; }
  });

  readHash();
  fetch("/gympass/studios.json").then((r) => {
    if (!r.ok) throw new Error(r.status === 503 ? "The studio data is being generated. Try again in an hour." : "Could not load studio data.");
    return r.json();
  }).then((d) => {
    data = d;
    cityNames = Object.fromEntries(d.cities.map((c) => [c.id, c.name]));
    state.people.forEach((p) => { p.passes = p.passes.filter((id) => passInfo(id)); });
    renderPeople();
    renderFilters();
    renderSources();
    update();
  }).catch((e) => { $("#count").textContent = e.message; });
})();
