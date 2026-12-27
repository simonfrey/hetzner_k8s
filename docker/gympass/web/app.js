"use strict";
// State lives in the URL hash so a comparison can be shared:
// #q=text&p=Du:usc.classic,wellpass.wellpass;Anna:wellhub.gold&m=52.52_13.405_12 (map centre and zoom)
(function () {
  const PAGE = 100;
  const SHORT = { usc: "USC", wellpass: "Wellpass", wellhub: "Wellhub", epassi: "Epassi", classpass: "ClassPass" };
  // South-west and north-east corner of Germany; the map can't leave it.
  const GERMANY = [[47.2, 5.8], [55.1, 15.1]];
  const num = (n) => n.toLocaleString("de-DE");
  const date = (iso) => iso.slice(0, 10).split("-").reverse().join(".");
  // Names from links and visits from the time the page was in English.
  const germanName = (n) => (n === "You" ? "Du" : n.replace(/^Friend( \d+)?$/, (_, i) => "Person " + (i ? +i + 1 : 2)));
  let data = null;
  let state = { q: "", people: [{ name: "Du", passes: [] }] };
  let shown = PAGE;
  let cityNames = {};
  let cityByName = new Map(); // lower-case name, with and without "(Bundesland)" -> city ids
  let results = []; // current matches, drawn by drawMarkers()
  let linkView = null; // map position from the link, used once instead of zooming to the results
  let fitsGermany = false; // last automatic zoom showed the whole country
  let listFixed = false; // after a click on a list card, until the map is moved by hand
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
    const m = (h.get("m") || "").split("_").map(Number);
    if (typeof L !== "undefined" && m.length === 3 && m.every(Number.isFinite) && L.latLngBounds(GERMANY).pad(0.05).contains([m[0], m[1]])) {
      linkView = { center: [m[0], m[1]], zoom: Math.min(Math.max(m[2], 0), 19) };
    }
    // URL hash > page preset (comparison pages) > last visit.
    const preset = document.body.dataset.preset || "";
    if (!h.get("q") && document.body.dataset.q && !h.get("p")) state.q = document.body.dataset.q;
    const p = h.get("p") || preset;
    if (p) {
      state.people = p.split(";").map((chunk, i) => {
        const [name, passes] = chunk.includes(":") ? chunk.split(":") : [chunk, ""];
        return { name: name ? germanName(name) : (i ? "Person " + (i + 1) : "Du"), passes: (passes || "").split(",").filter(Boolean).slice(0, 1) };
      });
    } else {
      try {
        const saved = JSON.parse(localStorage.getItem("gympass-people") || "null");
        if (Array.isArray(saved) && saved.length) state.people = saved.map((p) => ({ ...p, name: germanName(String(p.name || "?")), passes: (p.passes || []).slice(0, 1) }));
      } catch (e) { /* ignore */ }
    }
  }
  function writeHash() {
    const clean = (s) => s.replace(/[;:,&=#]/g, " ").trim();
    const h = new URLSearchParams();
    if (state.q) h.set("q", state.q);
    h.set("p", state.people.map((p) => clean(p.name) + ":" + p.passes.join(",")).join(";"));
    // Left out while all of Germany is shown: that fits every screen by itself.
    if (map && !(fitsGermany && map.getZoom() <= map.getMinZoom())) {
      const c = map.getCenter();
      h.set("m", [c.lat.toFixed(4), c.lng.toFixed(4), map.getZoom()].join("_"));
    }
    try { history.replaceState(null, "", "#" + h.toString()); } catch (e) { /* Safari limits the number of calls */ }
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
    const s = el("select", { "aria-label": "Mitgliedschaft" });
    s.append(el("option", { value: "", text: "Mitgliedschaft wählen…" }));
    for (const [key, p] of Object.entries(data.providers)) {
      const g = el("optgroup", { label: p.name + (p.access === "employer" ? " (über Arbeitgeber)" : "") });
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
      sel.setAttribute("aria-label", "Mitgliedschaft von " + person.name);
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
    const only = (p) => (p.cities ? ", bisher nur " + (p.cities.length > 3 ? p.cities.length + " Großstädte" : p.cities.map((c) => cityNames[c] || c).join(" und ")) : "");
    const parts = Object.values(data.providers).map((p) => `${p.name}: ${num(p.count)} Studios (${date(p.scraped_at)}${only(p)})`);
    const s = data.stats || {};
    $("#sources").textContent = "Quellen: " + parts.join(" · ") +
      (s.multi_provider_venues ? ` · ${num(s.multi_provider_venues)} Studios bei mehreren Anbietern` : "");
  }

  // ---- filtering + results ------------------------------------------------------
  function filtered() {
    const active = state.people.filter((p) => p.passes.some((id) => passInfo(id)));
    // Exactly a city name ("Hof", "Halle (Saale)"): that city only, not every "Bahnhofstraße".
    const inCity = cityByName.get(state.q.toLowerCase());
    const words = inCity ? [] : state.q.toLowerCase().split(/\s+/).filter(Boolean);
    const res = [];
    for (const v of data.venues) {
      if (inCity && !inCity.has(v.c)) continue;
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
      if (prov === "wellpass") text += plusOnly ? " nur Plus1" : (e.m & 2 ? " + Plus1" : "");
      const url = safeUrl(e.u);
      const b = el(url ? "a" : "span", { class: "badge", text, title: (e.n ? "Eingetragen als: " + e.n : p.name) + (url ? " (öffnet " + p.name + ")" : "") });
      if (url) { b.setAttribute("href", url); b.setAttribute("target", "_blank"); b.setAttribute("rel", "noopener"); }
      badges.append(b);
    }
    li.append(badges);
    li.addEventListener("click", (ev) => {
      if (ev.target.closest("a")) return;
      if (!map || ev.target.closest(".leaflet-popup")) return;
      listFixed = true;
      const at = [v.lat, v.lng], zoom = Math.max(map.getZoom(), 15);
      if (!desktop.matches) {
        setView("map");
        $(".results").scrollIntoView({ block: "start" });
        map.invalidateSize();
        map.setView(at, zoom, { animate: false });
      } else map.flyTo(at, zoom, { duration: 0.6 });
      openPopup({ v, access, people });
    });
    return li;
  }

  function renderResults(resetPaging) {
    if (resetPaging) shown = PAGE;
    const { res, active } = filtered();
    let head;
    if (!active.length) head = "Studios in ganz Deutschland";
    else if (active.length === 1) head = `Studios für ${active[0].name === "Du" ? "dich" : active[0].name}`;
    else head = `gemeinsame Studios: ${active.map((p) => p.name).join(" & ")}`;
    $("#count-num").textContent = num(res.length);
    $("#count").textContent = head;

    listFixed = false;
    renderMap(res);
    renderList();
  }

  // Next to the map (desktop) the list only has the studios in the visible part of it.
  function renderList() {
    const beside = desktop.matches && map;
    const view = beside && map.getBounds();
    const res = beside ? results.filter((r) => view.contains([r.v.lat, r.v.lng])) : results;
    $("#in-view").hidden = res.length === results.length;
    $("#in-view").textContent = `${num(res.length)} von ${num(results.length)} im Kartenausschnitt`;

    const list = $("#list");
    list.textContent = "";
    if (!res.length && results.length) list.append(el("li", { class: "empty", text: "Kein Studio in diesem Kartenausschnitt. Verschiebe die Karte oder zoome heraus." }));
    else if (!res.length) list.append(el("li", { class: "empty", text: "Kein Studio passt für alle. Probiere einen höheren Tarif oder lösche die Suche." }));
    res.slice(0, shown).forEach((r) => list.append(venueItem(r)));
    $("#more").hidden = res.length <= shown;
    $("#more").textContent = `Mehr anzeigen (noch ${num(res.length - shown)})`;
  }

  function renderMap(res) {
    results = res;
    if (typeof L === "undefined") return;
    if (!map) {
      map = L.map("map", {
        preferCanvas: true, maxBounds: L.latLngBounds(GERMANY).pad(0.05), maxBoundsViscosity: 1, zoomSnap: 0.25,
      });
      limitZoom();
      map.fitBounds(GERMANY);
      map.on("moveend", () => {
        drawMarkers();
        writeHash();
        if (desktop.matches && !listFixed) { shown = PAGE; renderList(); }
      });
      for (const e of ["pointerdown", "wheel", "keydown"]) {
        map.getContainer().addEventListener(e, () => { listFixed = false; }, { capture: true, passive: true });
      }
      L.tileLayer("https://tile.openstreetmap.org/{z}/{x}/{y}.png", {
        maxZoom: 19,
        attribution: '&copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>',
      }).addTo(map);
      layer = L.layerGroup().addTo(map);
      const legend = L.control({ position: "bottomleft" });
      legend.onAdd = () => el("div", { class: "legend" },
        el("span", { class: "dot volt" }), "Bei mehreren Anbietern", el("span", { class: "dot ink" }), "Bei einem Anbieter");
      legend.addTo(map);
      // Keep the tiles filling the box when the layout changes size.
      if (window.ResizeObserver) new ResizeObserver(() => { map.invalidateSize(); limitZoom(); }).observe(document.getElementById("map"));
    }
    // Zoom to the matches whenever the result set changes (not on every name edit).
    const sig = res.length + ":" + (res[0] ? res[0].v.n : "");
    const same = sig === lastFit;
    lastFit = sig;
    if (!same) {
      map.closePopup();
      map.invalidateSize();
      const pts = res.map((r) => [r.v.lat, r.v.lng]);
      // Mostly one city (a city page or a search for it): zoom to that city, ignore outliers.
      const byCity = {};
      res.forEach((r) => { byCity[r.v.c] = (byCity[r.v.c] || 0) + 1; });
      const [top, n] = Object.entries(byCity).sort((a, b) => b[1] - a[1])[0] || [null, 0];
      const fit = top && n >= 0.8 * res.length ? res.filter((r) => r.v.c === top).map((r) => [r.v.lat, r.v.lng]) : pts;
      const b = fit.length ? L.latLngBounds(fit) : null;
      // Results all over the country (or none): the whole of Germany.
      fitsGermany = !b || b.getNorth() - b.getSouth() > 6;
      if (linkView) map.setView(linkView.center, Math.max(linkView.zoom, map.getMinZoom()), { animate: false });
      else if (fitsGermany) map.fitBounds(GERMANY, { animate: false });
      else map.fitBounds(b, { padding: [24, 24], maxZoom: 15, animate: false });
      linkView = null;
    }
    drawMarkers();
  }

  // Zooming out ends where all of Germany is visible, whatever the size of the map.
  function limitZoom() {
    if (!map.getSize().x || !map.getSize().y) return; // hidden behind the list
    map.options.minZoom = 0; // getBoundsZoom() never goes below it
    map.setMinZoom(map.getBoundsZoom(GERMANY));
  }

  // Popups are not tied to a marker: drawMarkers() replaces the markers on every move.
  function openPopup(r) {
    L.popup({ offset: [0, -4] }).setLatLng([r.v.lat, r.v.lng]).setContent(venueItem(r)).openOn(map);
  }

  // Only the visible part, and one dot where several would cover each other.
  // Tens of thousands of markers would make phones stutter.
  function drawMarkers() {
    layer.clearLayers();
    const zoom = map.getZoom(), view = map.getBounds().pad(0.1), cells = new Map();
    const cell = zoom >= 14 ? 1 : 5; // px
    for (const r of results) {
      if (!view.contains([r.v.lat, r.v.lng])) continue;
      const p = map.project([r.v.lat, r.v.lng], zoom);
      const key = Math.round(p.x / cell) + ":" + Math.round(p.y / cell);
      const c = cells.get(key);
      const multi = Object.keys(r.v.p).length > 1;
      if (!c) cells.set(key, { r, n: 1, multi });
      else { c.n++; if (multi && !c.multi) { c.r = r; c.multi = true; } }
    }
    const small = cells.size > 1200;
    // Studios on several platforms last, so they are on top.
    for (const { r, n, multi } of [...cells.values()].sort((a, b) => a.multi - b.multi)) {
      const m = L.circleMarker([r.v.lat, r.v.lng], {
        radius: small ? 4 : 7, weight: small ? 1 : 2, color: multi ? "#111" : "#fff", fillOpacity: 1,
        fillColor: multi ? "#d7ff00" : "#111",
      });
      const zoomIn = n > 1 && zoom < 14;
      m.on("click", () => (zoomIn ? map.setView(m.getLatLng(), Math.min(zoom + 3, 15)) : openPopup(r)));
      if (canHover) m.bindTooltip(zoomIn ? `${n} Studios` : r.v.n);
      layer.addLayer(m);
    }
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
  $("#more").addEventListener("click", () => { shown += PAGE; renderList(); });
  $("#add-person").addEventListener("click", () => {
    state.people.push({ name: "Person " + (state.people.length + 1), passes: [] });
    renderPeople(); update();
    const names = document.querySelectorAll(".pname");
    names[names.length - 1].select();
  });
  $("#share").addEventListener("click", async () => {
    writeHash();
    try { await navigator.clipboard.writeText(location.href); $("#share-msg").textContent = "Link kopiert."; }
    catch (e) { $("#share-msg").textContent = "Kopiere die Adresse aus der Adresszeile."; }
  });

  desktop.addEventListener("change", () => { if (data) renderList(); });

  // Another link pasted into the same tab (our own changes don't fire this event).
  addEventListener("hashchange", () => location.reload());

  readHash();
  fetch("/gemeinsam-trainieren/studios.json").then((r) => {
    if (!r.ok) throw new Error(r.status === 503 ? "Die Studiodaten werden gerade erstellt. Versuch es in einer Stunde nochmal." : "Die Studiodaten konnten nicht geladen werden.");
    return r.json();
  }).then((d) => {
    data = d;
    cityNames = Object.fromEntries(d.cities.map((c) => [c.id, c.name]));
    for (const c of d.cities) {
      for (const n of new Set([c.name, c.name.replace(/ \(.*\)$/, "")])) {
        const k = n.toLowerCase();
        cityByName.set(k, (cityByName.get(k) || new Set()).add(c.id));
      }
    }
    state.people.forEach((p) => { p.passes = p.passes.filter((id) => passInfo(id)); });
    renderPeople();
    renderFilters();
    renderSources();
    update();
  }).catch((e) => { $("#count").textContent = e.message; });
})();
