"use strict";
// State lives in the URL hash so a comparison can be shared:
// #c=berlin&k=gym,yoga&q=text&p=You:usc.classic,wellpass.wellpass;Anna:wellhub.gold
(function () {
  const PAGE = 100;
  const COLORS = { usc: "#3b5bdb", wellpass: "#e8590c", wellhub: "#c2255c", epassi: "#2b8a3e" };
  let data = null;
  let state = { city: "berlin", cats: [], q: "", people: [{ name: "You", passes: [] }] };
  let shown = PAGE;
  let map = null, layer = null, mapCity = null;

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
    if (h.get("c")) state.city = h.get("c");
    state.cats = (h.get("k") || "").split(",").filter(Boolean);
    state.q = h.get("q") || "";
    if (h.get("p")) {
      state.people = h.get("p").split(";").map((chunk, i) => {
        const [name, passes] = chunk.includes(":") ? chunk.split(":") : [chunk, ""];
        return { name: name || (i ? "Friend " + i : "You"), passes: (passes || "").split(",").filter(Boolean) };
      });
    } else {
      try {
        const saved = JSON.parse(localStorage.getItem("gympass-people") || "null");
        if (Array.isArray(saved) && saved.length) state.people = saved;
      } catch (e) { /* ignore */ }
    }
  }
  function writeHash() {
    const clean = (s) => s.replace(/[;:,&=#]/g, " ").trim();
    const h = new URLSearchParams();
    h.set("c", state.city);
    if (state.cats.length) h.set("k", state.cats.join(","));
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
      const ul = node.querySelector(".passes");
      const passes = person.passes.length ? person.passes : [""];
      passes.forEach((id, i) => {
        const sel = passSelect(id);
        sel.addEventListener("change", () => {
          if (person.passes.length === 0) person.passes.push(sel.value);
          else person.passes[i] = sel.value;
          person.passes = person.passes.filter(Boolean);
          renderPeople(); update();
        });
        const li = el("li", null, sel);
        if (person.passes.length > 1) {
          const x = el("button", { type: "button", class: "ghost small", "aria-label": "Remove membership", text: "×" });
          x.addEventListener("click", () => { person.passes.splice(i, 1); renderPeople(); update(); });
          li.append(x);
        }
        ul.append(li);
      });
      node.querySelector(".add-pass").addEventListener("click", () => {
        if (!person.passes.length) return ul.querySelector("select").focus();
        person.passes.push("");
        renderPeople();
        const sels = $("#people").querySelectorAll(".person")[pi].querySelectorAll("select");
        sels[sels.length - 1].focus();
      });
      box.append(node);
    });
  }

  function renderFilters() {
    const city = $("#city");
    city.textContent = "";
    for (const c of data.cities) city.append(el("option", { value: c.id, text: c.name }));
    if (!data.cities.some((c) => c.id === state.city)) state.city = data.cities[0].id;
    city.value = state.city;
    city.addEventListener("change", () => { state.city = city.value; update(); });

    const cats = $("#cats");
    for (const [key, label] of Object.entries(data.categories)) {
      const cb = el("input", { type: "checkbox", value: key });
      cb.checked = state.cats.includes(key);
      cb.addEventListener("change", () => {
        state.cats = [...cats.querySelectorAll("input:checked")].map((x) => x.value);
        update();
      });
      cats.append(el("label", { class: "chip" }, cb, el("span", { text: label })));
    }
    const q = $("#q");
    q.value = state.q;
    let t = null;
    q.addEventListener("input", () => { clearTimeout(t); t = setTimeout(() => { state.q = q.value.trim(); update(); }, 150); });
  }

  function renderSources() {
    const parts = Object.values(data.providers).map((p) => `${p.name}: ${p.count.toLocaleString()} studios (${p.scraped_at.slice(0, 10)})`);
    const s = data.stats || {};
    $("#sources").textContent = "Sources: " + parts.join(" · ") +
      (s.multi_provider_venues ? ` · ${s.multi_provider_venues.toLocaleString()} studios matched across providers` : "");
  }

  // ---- filtering + results ------------------------------------------------------
  function filtered() {
    const active = state.people.filter((p) => p.passes.some((id) => passInfo(id)));
    const q = state.q.toLowerCase();
    const res = [];
    for (const v of data.venues) {
      if (v.c !== state.city) continue;
      if (state.cats.length && !(v.k || []).some((k) => state.cats.includes(k))) continue;
      if (q) {
        const hay = (v.n + " " + (v.a || "") + " " + Object.values(v.p).map((e) => e.n || "").join(" ")).toLowerCase();
        if (!hay.includes(q)) continue;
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
    if (v.a) li.append(el("p", { class: "addr", text: v.a }));
    if (v.k) li.append(el("p", { class: "cats", text: v.k.map((k) => data.categories[k] || k).join(" · ") }));
    if (people.length) {
      const who = el("ul", { class: "who" });
      people.forEach((p, i) => who.append(el("li", null, el("b", { text: p.name + ": " }), access[i].map((a) => a.label).join(", "))));
      li.append(who);
    }
    const badges = el("div", { class: "badges" });
    for (const [prov, e] of Object.entries(v.p)) {
      const p = data.providers[prov];
      if (!p) continue;
      const low = p.plans.findIndex((_, i) => (e.m >> i) & 1);
      const plusOnly = prov === "wellpass" && e.m === 2;
      let text = p.name;
      if (prov === "usc" || prov === "wellhub") text += " " + p.plans[low].name + (low < p.plans.length - 1 ? "+" : "");
      if (prov === "wellpass") text += plusOnly ? " (Plus1 only)" : (e.m & 2 ? " + Plus1" : "");
      const url = safeUrl(e.u);
      const b = el(url ? "a" : "span", { class: "badge " + prov, text, title: e.n ? "Listed as: " + e.n : p.name });
      if (url) { b.setAttribute("href", url); b.setAttribute("target", "_blank"); b.setAttribute("rel", "noopener"); }
      badges.append(b);
    }
    li.append(badges);
    return li;
  }

  function renderResults(resetPaging) {
    if (resetPaging) shown = PAGE;
    const { res, active } = filtered();
    const cityName = (data.cities.find((c) => c.id === state.city) || {}).name || "";
    let head;
    if (!active.length) head = `${res.length.toLocaleString()} studios in ${cityName}. Add a membership to filter.`;
    else if (active.length === 1) head = `${res.length.toLocaleString()} studios in ${cityName} for ${active[0].name}`;
    else head = `${res.length.toLocaleString()} studios in ${cityName} where ${active.map((p) => p.name).join(" & ")} can all train`;
    $("#count").textContent = head;

    const list = $("#list");
    list.textContent = "";
    if (!res.length) list.append(el("li", { class: "empty", text: "No studio matches. Try another category or a higher plan." }));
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
    }
    if (mapCity !== state.city) {
      const c = data.cities.find((x) => x.id === state.city);
      map.setView([c.lat, c.lng], 12);
      mapCity = state.city;
    }
    layer.clearLayers();
    for (const r of res) {
      const provs = Object.keys(r.v.p);
      const m = L.circleMarker([r.v.lat, r.v.lng], {
        radius: 5, weight: 1, color: "#fff", fillOpacity: 0.85,
        fillColor: provs.length > 1 ? "#0b6e4f" : COLORS[provs[0]] || "#555",
      });
      m.bindPopup(() => venueItem(r));
      layer.addLayer(m);
    }
  }

  function update(resetPaging = true) {
    writeHash();
    renderResults(resetPaging);
  }

  // ---- boot ----------------------------------------------------------------------
  document.querySelectorAll(".view-toggle button").forEach((b) => b.addEventListener("click", () => {
    document.querySelectorAll(".view-toggle button").forEach((x) => x.classList.toggle("on", x === b));
    $(".panes").dataset.view = b.dataset.view;
    if (map) setTimeout(() => map.invalidateSize(), 0);
  }));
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
  fetch("studios.json").then((r) => {
    if (!r.ok) throw new Error(r.status === 503 ? "The studio data is being generated. Try again in an hour." : "Could not load studio data.");
    return r.json();
  }).then((d) => {
    data = d;
    state.people.forEach((p) => { p.passes = p.passes.filter((id) => passInfo(id)); });
    renderPeople();
    renderFilters();
    renderSources();
    update();
  }).catch((e) => { $("#count").textContent = e.message; });
})();
