'use strict';
const $ = s => document.querySelector(s);
const esc = s => String(s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const content = $('#content'), filterBox = $('#filter'), dlg = $('#dlg');

// ---------- state ----------
let list = null;            // current list
let tasks = new Map();      // id -> item; ids below 0 are not saved yet
let kids = new Map();       // parent id -> ordered child ids
let rev = 0;
let sel = 0, anchor = 0, marks = new Set();
let focusId = 0;            // hoisted item, 0 = whole list
let folded = new Set(), hideClosed = true;
let query = '';
let edit = null;            // {id, isNew, el, parse}
let undoStack = [];
let backs = new Map();     // id -> [{id, text}], the items that link to it
let cards = new Map();     // address -> preview of the page
let view = 'start';         // start | list | due | login

const childrenOf = id => kids.get(id) || [];
const setKids = (p, a) => a.length ? kids.set(p, a) : kids.delete(p);

const listURL = () => `/checklists/${list.id}`;
// On the due page items belong to different lists.
const listOf = id => view === 'due' ? tasks.get(id).checklist_id : list.id;
const touch = matchMedia('(pointer: coarse)').matches;
addEventListener('beforeunload', e => { if (edit && edit.el.value !== edit.before) e.preventDefault(); });
// iOS may close a page in the background at any time.
document.addEventListener('visibilitychange', () => { if (document.hidden && touch && edit) finish(true); });

function rebuild() {
  kids = new Map();
  for (const t of tasks.values()) { if (!kids.has(t.parent_id)) kids.set(t.parent_id, []); kids.get(t.parent_id).push(t.id); }
  for (const a of kids.values()) a.sort((x, y) => tasks.get(x).ord - tasks.get(y).ord || x - y);
}

// ---------- changing the tree locally ----------
function detach(id) { const t = tasks.get(id); setKids(t.parent_id, childrenOf(t.parent_id).filter(x => x !== id)); }
function attach(id, parent, after) {
  const t = tasks.get(id), a = childrenOf(parent).filter(x => x !== id);
  const i = after ? a.indexOf(after) + 1 || a.length : 0;
  const lo = i ? tasks.get(a[i - 1]).ord : null, hi = i < a.length ? tasks.get(a[i]).ord : null;
  t.ord = lo === null ? (hi === null ? 1024 : hi - 1024) : hi === null ? lo + 1024 : (lo + hi) / 2;
  t.parent_id = parent;
  a.splice(i, 0, id); setKids(parent, a);
}
const before = id => { const a = childrenOf(tasks.get(id).parent_id); return a[a.indexOf(id) - 1] || 0; };
function subtree(id) { const out = [id]; for (let i = 0; i < out.length; i++) out.push(...childrenOf(out[i])); return out; }
function rollUp(id) {
  while (id) {
    const t = tasks.get(id), st = childrenOf(id).map(k => tasks.get(k).status);
    if (!t || !st.length) return;
    const want = st.includes(0) ? 0 : st.includes(1) ? 1 : 2;
    if (t.status === want) return;
    t.status = want; id = t.parent_id;
  }
}

// ---------- actions with undo ----------
let group = null;
function remember(undo) { if (group) group.push(undo); else undoStack.push([undo]); if (undoStack.length > 200) undoStack.shift(); }
function batch(fn) { group = []; try { fn(); } finally { const g = group; group = null; if (g.length) undoStack.push(g); } }
function undo() {
  const g = undoStack.pop();
  if (!g) return toast('Nothing to undo');
  const keep = undoStack; undoStack = [];
  for (const f of g.reverse()) f();
  undoStack = keep; render();
}
function place(id, parent, after) {
  const t = tasks.get(id), p0 = t.parent_id, a0 = before(id);
  if (p0 === parent && a0 === after) return;
  const op = { kind: 'place', list: list.id, id, parent, after };
  replay(op, list.id);
  if (edit && edit.isNew && edit.id === id) return; // sent together with its text
  send(op);
  remember(() => tasks.has(rid(id)) && place(rid(id), rid(p0), rid(a0)));
}
function change(id, body, local, old) {
  const op = { kind: 'put', list: listOf(id), id, body, local };
  replay(op); send(op);
  if (old) remember(() => tasks.has(rid(id)) && change(rid(id), old.body, old.local));
}
function setStatus(id, st) {
  const leaves = subtree(id).filter(x => !childrenOf(x).length).map(x => [x, tasks.get(x).status]).filter(([, s]) => s !== st);
  const op = { kind: 'status', list: listOf(id), id, status: st };
  replay(op); send(op);
  remember(() => leaves.forEach(([x, s]) => tasks.has(rid(x)) && setStatus(rid(x), s)));
}
function forget(id) { const p = tasks.get(id).parent_id; detach(id); for (const x of subtree(id)) { tasks.delete(x); kids.delete(x); } rollUp(p); }
const copyOf = id => structuredClone(subtree(id).map(x => tasks.get(x)));
function remove(id) {
  const items = copyOf(id), op = { kind: 'delete', list: list.id, id };
  replay(op); send(op);
  remember(() => { const op = { kind: 'restore', list: list.id, id, items }; replay(op, list.id); send(op); sel = rid(id); });
}
function moveTo(id, to, parent = 0) {
  const from = list.id, items = copyOf(id), p = tasks.get(id).parent_id, a = before(id), op = { kind: 'move', list: from, to, id, items, parent };
  replay(op, from); send(op);
  remember(() => { const back = { kind: 'move', list: to, to: from, id, items }; replay(back, from); send(back); place(rid(id), rid(p), rid(a)); });
}

// ---------- drawing ----------
const linkRe = /`([^`]+)`|\[([^\]]+)\]\(((?:https?:\/\/|mailto:)(?:[^\s()]|\([^\s()]*\))+|\/item\/-?\d+)\)|(https?:\/\/[^\s<>]*[^\s<>.,:;!?"')\]])|\*\*(.+?)\*\*|~~(.+?)~~/g;
function md(s) {
  let out = '', i = 0;
  for (const m of s.matchAll(linkRe)) {
    out += esc(s.slice(i, m.index)); i = m.index + m[0].length;
    if (m[1]) out += `<code>${esc(m[1])}</code>`;
    else if (m[3]?.startsWith('/')) out += `<a href="${m[3]}">${esc(m[2])}</a>`;
    else if (m[3] || m[4]) out += `<a href="${esc(m[3] || m[4])}" target="_blank" rel="noopener noreferrer">${esc(m[2] || m[4])}</a>`;
    else if (m[5]) out += `<b>${md(m[5])}</b>`;
    else out += `<s>${md(m[6])}</s>`;
  }
  return out + esc(s.slice(i));
}
// Text without markup, for menus and as the text of a link to the item.
const plain = s => s.replace(/\[([^\]]+)\]\([^\s)]*\)/g, '$1').replace(/[`\n]+/g, ' ').trim();
const isoDay = d => `${d.getFullYear()}/${String(d.getMonth() + 1).padStart(2, '0')}/${String(d.getDate()).padStart(2, '0')}`;
function dueClass(t) {
  if (!t.due) return '';
  if (t.due === 'ASAP') return 'dueAsap';
  const d = isoDay(new Date());
  return t.due < d ? 'dueOverdue' : t.due === d ? 'dueToday' : 'dueFuture';
}
// The first link of a text, as the server looks it up (previews.go).
const firstRe = /`[^`]+`|\[[^\]]+\]\((https?:\/\/(?:[^\s()]|\([^\s()]*\))+)\)|(https?:\/\/[^\s<>]*[^\s<>.,:;!?"')\]])/g;
function firstLink(s) {
  for (const m of s.matchAll(firstRe)) if (m[1] || m[2]) return (m[1] || m[2]).replace(/\(/g, '%28').replace(/\)/g, '%29');
  return '';
}
function cardHTML(t) {
  const p = cards.get(firstLink(t.content)); if (!p) return '';
  const text = p.summary || (t.content.includes(p.title) ? '' : p.title);
  if (!text && !p.image) return '';
  return `<a class="card" href="${esc(p.url)}" target="_blank" rel="noopener noreferrer" tabindex="-1">${p.image ? `<img loading="lazy" src="/previews/${esc(p.image)}" alt="">` : ''}<span><small>${esc(p.site)}</small><span class="sum">${esc(text)}</span></span></a>`;
}
function rowHTML(t) {
  const files = (t.attachments || []).map(a => /^image\//.test(a.content_type)
    ? `<a class="pic" href="${a.url}" target="_blank"><img loading="lazy" src="${a.url}" alt="${esc(a.name)}"></a>`
    : `<a href="${a.url}" target="_blank">${esc(a.name)}</a>`).join('');
  return `<span class="text">${md(t.content) || '&nbsp;'}</span>` +
    Object.keys(t.tags || {}).map(x => `<span class="tag">#${esc(x)}</span>`).join('') +
    (t.due ? `<span class="due">${esc(t.due)}</span>` : '') + (files ? `<div class="files">${files}</div>` : '') + cardHTML(t) +
    ((t.notes || []).length ? `<ul class="comments">${t.notes.map(n => `<li>${md(n.comment)}</li>`).join('')}</ul>` : '') +
    (backs.has(t.id) ? `<div class="back">Linked from: ${backs.get(t.id).map(x => `<a href="/item/${x.id}">${esc(x.text)}</a>`).join(' · ')}</div>` : '');
}
function matches(t, words) {
  const hay = (t.content + ' ' + Object.keys(t.tags || {}).map(x => '#' + x).join(' ') + ' ' + (t.notes || []).map(n => n.comment).join(' ')).toLowerCase();
  return words.every(w => hay.includes(w));
}
let rows = []; // visible ids in order
function visible() {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean), out = [];
  let hit = null;
  if (words.length) {
    hit = new Map();
    for (const t of tasks.values()) if (matches(t, words) && !(hideClosed && t.status)) {
      hit.set(t.id, true);
      for (let p = t.parent_id; p && !hit.has(p); p = tasks.get(p)?.parent_id) hit.set(p, false);
    }
  }
  let hidden = 0;
  const walk = (id, d) => {
    const t = tasks.get(id), editing = edit && edit.id === id;
    if (hit ? !hit.has(id) && !editing : hideClosed && t.status && !editing) { if (t.status) hidden++; return; }
    out.push({ t, d, context: hit ? !hit.get(id) : false });
    if (hit || !folded.has(id) || id === focusId) for (const k of childrenOf(id)) walk(k, d + 1);
  };
  if (focusId && tasks.has(focusId)) walk(focusId, 0); else { focusId = 0; for (const k of childrenOf(0)) walk(k, 0); }
  return { out, hidden };
}
const els = new Map();
function render() {
  if (view !== 'list') return;
  document.title = list.name + ' – Lists';
  $('#title').innerHTML = esc(list.name);
  const { out, hidden } = visible();
  const old = rows; rows = out.map(x => x.t.id);
  if (!rows.includes(sel)) { // the selected item is gone: take its nearest neighbour
    const i = old.indexOf(sel), s = new Set(rows);
    sel = [...old.slice(i + 1), ...old.slice(0, Math.max(i, 0)).reverse()].find(x => s.has(x)) || rows[0] || 0;
  }
  marks = new Set([...marks].filter(x => tasks.has(x)));
  let at = content.firstElementChild;
  if (!at || !at.classList.contains('crumbs')) { content.textContent = ''; els.clear(); content.append(Object.assign(document.createElement('div'), { className: 'crumbs' })); at = content.firstElementChild; }
  const path = []; for (let p = focusId && tasks.get(focusId).parent_id; p; p = tasks.get(p).parent_id) path.unshift(tasks.get(p).content.slice(0, 40));
  at.textContent = focusId ? [list.name, ...path].join(' › ') : ''; at.hidden = !focusId;
  const live = new Set(rows);
  for (const [id, el] of els) if (!live.has(id)) { el.remove(); els.delete(id); }
  for (const { t, d, context } of out) {
    let el = els.get(t.id);
    const n = childrenOf(t.id).length, isFolded = folded.has(t.id) && n > 0 && !query && t.id !== focusId;
    const editing = edit && edit.id === t.id;
    if (!el) { el = document.createElement('div'); el.dataset.id = t.id; els.set(t.id, el); }
    if (!editing) {
      const sig = JSON.stringify([t.content, t.tags, t.due, t.notes, t.attachments, backs.get(t.id), cards.get(firstLink(t.content)), n > 0, isFolded]);
      if (el.sig !== sig) { el.innerHTML = (n ? `<span class="bullet">${isFolded ? '+' : '⁕'}</span>` : '') + rowHTML(t); el.sig = sig; }
    }
    el.className = ['task', d === 0 && 'top', t.status === 1 && 'closed', t.status === 2 && 'invalid', isFolded && 'folded', context && 'context',
      t.priority && 'p' + t.priority, dueClass(t), marks.has(t.id) && 'marked', t.id === sel && 'selected'].filter(Boolean).join(' ');
    el.style.setProperty('--d', d);
    if (at.nextElementSibling !== el) at.after(el);
    at = el;
  }
  let info = content.querySelector('.info');
  if (!info) info = Object.assign(document.createElement('div'), { className: 'info' });
  info.textContent = [!rows.length && (query ? 'Nothing found.' : 'Press Enter to add the first item.'), hidden && `${hidden} completed hidden (hc)`].filter(Boolean).join(' ');
  content.append(info);
}
function show(id) {
  if (view === 'due') { sel = id; content.querySelectorAll('.task').forEach(e => e.classList.toggle('selected', +e.dataset.id === id)); }
  else { els.get(sel)?.classList.remove('selected'); sel = id; els.get(id)?.classList.add('selected'); }
  content.querySelector('.task.selected')?.scrollIntoView({ block: 'nearest' });
}
function clearMarks() { if (marks.size) { marks.clear(); render(); } anchor = 0; }
function move(n, extend) {
  const i = rows.indexOf(sel), to = rows[Math.max(0, Math.min(rows.length - 1, i + n))];
  if (!to) return;
  if (!extend || view === 'due') { clearMarks(); return show(to); }
  anchor ||= sel; show(to);
  const [a, b] = [rows.indexOf(anchor), rows.indexOf(to)].sort((x, y) => x - y);
  marks = new Set(rows.slice(a, b + 1)); render();
}
// Items an action applies to: the marked ones without items below another marked one.
function targets() {
  if (!marks.size) return tasks.has(sel) ? [sel] : [];
  return rows.filter(id => { if (!marks.has(id)) return false; for (let p = tasks.get(id).parent_id; p; p = tasks.get(p).parent_id) if (marks.has(p)) return false; return true; });
}

// ---------- editing ----------
function startEdit(id, isNew) {
  const t = tasks.get(id);
  if (!t) return;
  edit = { id, isNew, before: t.content }; sel = id; render();
  const el = els.get(id), ta = document.createElement('textarea');
  ta.id = 'task_content'; ta.rows = 1; ta.value = t.content; ta.setAttribute('aria-label', 'Item text');
  edit.el = ta; el.sig = ''; el.querySelector('.text')?.remove(); el.innerHTML = ''; el.append(ta);
  const grow = () => { ta.style.height = 'auto'; ta.style.height = ta.scrollHeight + 'px'; };
  ta.addEventListener('input', e => { grow(); if (e.data?.endsWith('[') && ta.value.slice(0, ta.selectionStart).endsWith('[[')) linkItem(); }); grow();
  ta.addEventListener('blur', () => { if (edit && edit.el === ta && !edit.picking && document.hasFocus()) finish(true); });
  ta.addEventListener('keydown', editKey);
  ta.focus(); ta.setSelectionRange(ta.value.length, ta.value.length); el.scrollIntoView({ block: 'nearest' });
}
const blank = (id, list) => ({ id, checklist_id: list, parent_id: 0, content: '', status: 0, tags: {}, notes: [], attachments: [], priority: 0, due: null });
function addNew(parent, after) {
  const id = newId();
  tasks.set(id, blank(id, list.id));
  attach(id, parent, after); folded.delete(parent); marks.clear(); startEdit(id, true);
}
// Ends editing. Returns true if there is text (so Enter may go on with a new item).
function finish(save) {
  if (!edit) return false;
  const { id, isNew, el } = edit, text = el.value.trim(), t = tasks.get(id);
  if (!t) { edit = null; render(); return false; }
  if (isNew && (!save || !text)) { const b = before(id) || t.parent_id; edit = null; forget(id); if (b) sel = b; render(); return false; }
  edit = null; els.get(id).sig = null;
  const links = /\]\(\/item\//.test(t.content + text);
  if (save && text && text !== t.content) {
    if (isNew) {
      const local = smart(text, t);
      Object.assign(t, local); rollUp(t.parent_id);
      send({ kind: 'create', list: list.id, id, parent: t.parent_id, after: before(id), content: text, local });
      remember(() => tasks.has(rid(id)) && remove(rid(id)));
    } else {
      const old = t.content;
      change(id, { task: { content: text }, parse: true }, smart(text, t), { body: { task: { content: old } }, local: { content: old } });
    }
    if (links) refresh(); // for "Linked from"
  }
  render(); content.focus({ preventScroll: true });
  return !!text;
}
// The server has saved a new item: use its id everywhere from now on.
function adopt(temp, n) {
  real.set(temp, n.id);
  const t = tasks.get(temp);
  if (!t) return;
  tasks.delete(temp);
  tasks.set(n.id, Object.assign(t, { id: n.id }));
  setKids(t.parent_id, childrenOf(t.parent_id).map(x => x === temp ? n.id : x));
  if (kids.has(temp)) { kids.set(n.id, kids.get(temp)); kids.delete(temp); for (const k of childrenOf(n.id)) tasks.get(k).parent_id = n.id; }
  if (sel === temp) sel = n.id;
  if (anchor === temp) anchor = n.id;
  if (focusId === temp) focusId = n.id;
  if (edit && edit.id === temp) edit.id = n.id;
  if (marks.delete(temp)) marks.add(n.id);
  if (folded.delete(temp)) folded.add(n.id);
  rows = rows.map(x => x === temp ? n.id : x);
  const el = els.get(temp);
  if (el) { els.delete(temp); els.set(n.id, el); el.dataset.id = n.id; }
}
function editKey(e) {
  e.stopPropagation();
  if (e.isComposing) return;
  const wasNew = edit.isNew;
  if (e.key === 'Enter' && (!e.shiftKey || e.ctrlKey || e.metaKey)) {
    e.preventDefault();
    if (finish(true) && wasNew && !e.ctrlKey && !e.metaKey) { const t = tasks.get(sel); addNew(t.parent_id, sel); }
  } else if (e.key === 'Escape') { e.preventDefault(); finish(false); }
  else if (e.key === 'Tab') { e.preventDefault(); const ta = edit.el; (e.shiftKey ? outdent : indent)([edit.id]); render(); ta.focus(); }
}

// ---------- tree actions ----------
function indent(ids) {
  batch(() => { for (const id of ids) { const b = before(id); if (!b) continue; folded.delete(b); place(id, b, childrenOf(b).at(-1) || 0); } });
}
function outdent(ids) {
  batch(() => { for (const id of [...ids].reverse()) { const p = tasks.get(id).parent_id; if (!p || p === focusId) continue; place(id, tasks.get(p).parent_id, p); } });
}
function shift(n) {
  const id = sel, a = childrenOf(tasks.get(id).parent_id).filter(x => x === id || !(hideClosed && tasks.get(x).status)), i = a.indexOf(id);
  if (id === focusId || !a[i + n]) return;
  place(id, tasks.get(id).parent_id, n > 0 ? a[i + 1] : before(a[i - 1]));
}
function complete(st) {
  const ids = targets(); if (!ids.length) return;
  const to = ids.every(id => tasks.get(id).status === st) ? 0 : st;
  marks.clear(); anchor = 0;
  batch(() => ids.forEach(id => setStatus(id, to)));
}
function setAll(field, value, server) { // tags, due and priority on all targets
  const due = field === 'due' ? parseDue(value) : '';
  if (due === null) return toast('Date not understood: ' + value);
  batch(() => { for (const id of targets()) {
    const t = tasks.get(id), old = field === 'tags' ? Object.keys(t.tags || {}).join(',') : t[field] || (field === 'due' ? '' : 0);
    const asLocal = v => field === 'tags' ? { tags: Object.fromEntries(v.split(',').map(x => x.trim().replace(/^#/, '')).filter(Boolean).map(x => [x, false])) } : field === 'due' ? { due: parseDue(v) || null } : { [field]: v };
    change(id, { task: { [server]: value } }, asLocal(value), { body: { task: { [server]: old } }, local: asLocal(old) });
  } });
  render();
}
function save() { localStorage.setItem('list' + list.id, JSON.stringify({ folded: [...folded], hideClosed })); }
function hoist(id, push = true) {
  focusId = id; if (id) sel = id;
  if (push) history.pushState(null, '', listURL() + (id ? '#' + rid(id) : ''));
  render(); show(sel);
}
function asText(id, d = 0) { const t = tasks.get(id); return '  '.repeat(d) + '- ' + t.content.replace(/\n/g, ' ') + '\n' + childrenOf(id).map(k => asText(k, d + 1)).join(''); }

// ---------- dialogs ----------
function toast(s, ms = 5000) { const t = $('#toast'); t.textContent = s; clearTimeout(toast.t); toast.t = setTimeout(() => { t.textContent = ''; }, ms); }
function openDlg(html) { dlg.innerHTML = '<button class="x" aria-label="Close" tabindex="-1">×</button>' + html; if (!dlg.open) dlg.showModal(); dlg.scrollTop = 0; (dlg.querySelector('[autofocus]') || dlg).focus(); }
const closeDlg = () => dlg.open && dlg.close();
dlg.addEventListener('close', () => { if (dlg.open) return; /* the next one is open already */ dlg.innerHTML = ''; if (edit) { edit.picking = false; edit.el.focus(); } else content.focus({ preventScroll: true }); });
dlg.addEventListener('click', e => { // the button, or outside of the dialog
  const r = dlg.getBoundingClientRect(), out = e.target === dlg && (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom);
  if (out || e.target.matches('.x')) closeDlg();
});
dlg.addEventListener('keydown', e => e.stopPropagation());

function ask(title, value, cb, multiline) {
  openDlg(`<form><h2>${esc(title)}</h2>${multiline ? '<textarea autofocus></textarea>' : '<input autofocus autocomplete="off">'}</form>`);
  const i = dlg.querySelector('input,textarea'); i.value = value; if (!multiline) i.select();
  const ok = () => { const v = i.value; closeDlg(); cb(v); };
  dlg.querySelector('form').addEventListener('submit', e => { e.preventDefault(); ok(); });
  i.addEventListener('keydown', e => { if (multiline && e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); ok(); } });
}
// A searchable menu. source(text) returns [{label, hint, run}], maybe later.
function pick(title, source) {
  openDlg(`<h2>${esc(title)}</h2><input autofocus autocomplete="off" aria-label="${esc(title)}"><ul class="pick"></ul>`);
  const input = dlg.querySelector('input'), ul = dlg.querySelector('ul');
  let items = [], at = 0, turn = 0;
  const draw = () => {
    ul.innerHTML = items.map((x, i) => `<li data-i="${i}" class="${i === at ? 'selected' : ''}"><span>${esc(x.label)}</span><span class="hint">${esc(x.hint || '')}</span></li>`).join('');
    ul.children[at]?.scrollIntoView({ block: 'nearest' });
  };
  const load = async () => { const n = ++turn, r = await source(input.value.trim()); if (n === turn) { items = r; at = 0; draw(); } };
  const run = i => { const x = items[i]; if (x) { closeDlg(); x.run(); } };
  let timer; input.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(load, 80); });
  input.addEventListener('keydown', async e => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); at = Math.max(0, Math.min(items.length - 1, at + (e.key === 'ArrowDown' ? 1 : -1))); draw(); }
    if (e.key === 'Enter') { e.preventDefault(); clearTimeout(timer); if (timer) await load(); run(at); }
  });
  ul.addEventListener('click', e => { const li = e.target.closest('li'); if (li) run(+li.dataset.i); });
  load();
}
const has = (s, q) => q.toLowerCase().split(/\s+/).every(w => s.toLowerCase().includes(w));
function confirmDo(question, label, run) { pick(question, async () => [{ label: 'Cancel', run() {} }, { label, run }]); }
const guard = p => p.catch(e => toast(e.message));

function pickList(title, cb, extra) {
  let all;
  pick(title, async q => {
    all ||= (await loadLists()).filter(l => !l.archived);
    const out = all.filter(l => has(l.name, q)).map(l => ({ label: l.name, hint: `${l.item_count} items`, run: () => cb(l) }));
    if (extra) out.push(...await extra(q));
    return out;
  });
}
// Returns a search over the open items of all lists. Items for which skip(item)
// holds are left out, with everything below them.
function itemSearch(skip = () => false) {
  let every;
  const load = async () => {
    const [ts, ls] = await Promise.all([loadAll(), loadLists()]);
    const names = new Map(ls.map(l => [l.id, l.name])), by = new Map(ts.map(t => [t.id, t])), parents = new Set(ts.map(t => t.parent_id));
    const path = t => { const p = []; for (let x = by.get(t.parent_id); x; x = by.get(x.parent_id)) { if (skip(x)) return null; p.unshift(plain(x.content).slice(0, 30)); } return [names.get(t.checklist_id), ...p].join(' › '); };
    return { ts: ts.filter(t => !t.status && names.has(t.checklist_id) && !skip(t)), by, parents, path };
  };
  const row = (e, t) => { const hint = e.path(t); return hint === null ? null : { t, label: plain(t.content).slice(0, 160), hint }; };
  return {
    async find(q, parentsFirst) {
      const e = await (every ||= load());
      const rank = t => parentsFirst && e.parents.has(t.id) ? 1 : 0;
      return e.ts.filter(t => has(t.content, q)).sort((a, b) => rank(b) - rank(a) || (a.updated_at < b.updated_at ? 1 : -1)).slice(0, 100).map(t => row(e, t)).filter(Boolean);
    },
    async get(id) { const e = await (every ||= load()), t = e.by.get(rid(id)); return t && !t.status && !skip(t) ? row(e, t) : null; },
  };
}
// Asks for a list or an item, for moving something there.
function pickPlace(title, ids, cb) {
  const moving = new Set(ids), search = itemSearch(t => moving.has(t.id));
  const recent = JSON.parse(localStorage.getItem('places') || '[]');
  let all;
  const to = (l, t) => { // t: the item to go below, or nothing
    const p = { list: l.id, item: t ? t.id : 0 };
    localStorage.setItem('places', JSON.stringify([p, ...recent.filter(x => x.list !== p.list || rid(x.item) !== p.item)].slice(0, 8)));
    cb(l, t);
  };
  pick(title, async q => {
    all ||= (await loadLists()).filter(l => !l.archived);
    const one = new Map(all.map(l => [l.id, l])), out = [];
    const item = r => ({ label: r.label, hint: r.hint, run: () => to(one.get(r.t.checklist_id), r.t) });
    const whole = l => ({ label: l.name, hint: 'list', run: () => to(l) });
    if (!q) for (const p of recent) {
      if (!p.item) { if (one.has(p.list)) out.push(whole(one.get(p.list))); continue; }
      const r = await search.get(p.item);
      if (r && one.has(r.t.checklist_id)) out.push(item(r));
    }
    const used = new Set(q ? [] : recent.filter(p => !p.item).map(p => p.list));
    out.push(...all.filter(l => has(l.name, q) && !used.has(l.id)).map(whole));
    if (q.length > 1) out.push(...(await search.find(q, true)).filter(r => one.has(r.t.checklist_id)).map(item));
    return out;
  });
}
function moveItems() {
  const ids = targets(); if (!ids.length) return;
  pickPlace(ids.length > 1 ? `Move ${ids.length} items to` : 'Move to list or below item', ids, (l, t) => {
    const now = ids.map(rid).filter(x => tasks.has(x)); if (!now.length) return;
    const parent = t ? rid(t.id) : 0, gone = new Set(now.flatMap(subtree));
    if (gone.has(focusId)) focusId = 0;
    const i = rows.indexOf(now[0]), next = [...rows.slice(i + 1), ...rows.slice(0, Math.max(i, 0)).reverse()].find(x => !gone.has(x));
    // Each one becomes the first there, so the last one goes first.
    batch(() => { for (const id of [...now].reverse()) if (l.id === list.id) place(id, parent, 0); else moveTo(id, l.id, parent); });
    marks.clear(); anchor = 0; if (next) sel = next;
    render(); if (sel) show(sel); toast(`Moved to ${t ? plain(t.content).slice(0, 60) : l.name}`);
  });
}
// Typing [[ in an item: puts a link to another item there.
function linkItem() {
  const ed = edit, at = ed.el.selectionStart, search = itemSearch();
  ed.picking = true;
  pick('Link to item', async q => q.length < 2 ? [{ label: 'Type to find an item in any list', run() {} }] : (await search.find(q)).filter(r => r.t.id !== ed.id).map(r => ({ ...r, run() {
    if (edit !== ed) return;
    const text = r.label.slice(0, 80).replace(/[[\]]/g, '').replace(/(^|\s)[#^!]+(?=\S)/g, '$1').trim() || 'item';
    ed.el.setRangeText(`[${text}](/item/${rid(r.t.id)})`, at - 2, at, 'end'); ed.el.dispatchEvent(new Event('input'));
  } })));
}
async function openItem(id) {
  await leave();
  const t = (await loadAll()).find(t => t.id === rid(id));
  if (!t) return toast('This item does not exist any more');
  return go(t.checklist_id, t.id);
}
// Looks up the titles of items that are only an address.
async function fetchTitles(all) {
  const id = list.id, ids = targets();
  if (!all && !ids.length) return;
  await sync(); if (offline) return toast('This needs a connection');
  const r = await api('POST', `/checklists/${id}/titles`, all ? {} : { task_ids: ids.map(rid) });
  toast(r.queued ? `Looking up ${r.queued} title${r.queued > 1 ? 's' : ''}, they appear here one by one` : 'No items that are only an address');
}
async function fetchCards(all) {
  const id = list.id, ids = targets();
  if (!all && !ids.length) return;
  await sync(); if (offline) return toast('This needs a connection');
  const r = await api('POST', `/checklists/${id}/previews`, all ? {} : { task_ids: ids.map(rid) });
  toast(r.queued ? `Looking up ${r.queued} link${r.queued > 1 ? 's' : ''}, the previews appear here one by one` : 'No links without a preview');
}
async function trash() {
  await sync(); if (offline) return toast('This needs a connection');
  const r = await api('GET', '/trash'), day = s => new Date(s.replace(/\//g, '-').replace(' ', 'T').replace(' +0000', 'Z')).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' });
  const count = n => n ? ` · ${n} item${n > 1 ? 's' : ''} below` : '';
  const back = (path, to, item) => () => guard((async () => { await api('POST', path); await fresh(); await go(to, item); toast('Restored'); })());
  const all = [
    ...r.tasks.map(t => ({ at: t.deleted_at, label: plain(t.content).slice(0, 160), hint: `${t.checklist_name}${count(t.item_count)} · ${day(t.deleted_at)}`, run: back(`/checklists/${t.checklist_id}/tasks/${t.id}/restore`, t.checklist_id, t.id) })),
    ...r.lists.map(l => ({ at: l.deleted_at, label: `List: ${l.checklist_name}`, hint: `${l.item_count} items · ${day(l.deleted_at)}`, run: back(`/checklists/${l.id}/restore`, l.id) })),
  ].sort((a, b) => a.at < b.at ? 1 : -1);
  if (!all.length) return toast('Nothing was deleted in the last 30 days');
  pick('Restore what was deleted in the last 30 days', async q => all.filter(x => has(x.label + ' ' + x.hint, q)).slice(0, 200));
}
function switchList() {
  const search = itemSearch();
  pickList('Go to list or item', l => go(l.id), async q => {
    const out = q.length > 1 ? (await search.find(q)).map(r => ({ ...r, run: () => go(r.t.checklist_id, r.t.id) })) : [];
    out.push({ label: q ? `New list: ${q}` : 'New list…', run: () => q ? newList(q) : ask('Name of the new list', '', newList) });
    return out;
  });
}
const newList = name => name.trim() && guard(api('POST', '/checklists.json', { checklist: { name } }).then(async l => { await fresh(); go(l.id); }));
// Lists themselves can only be changed with a connection.
const fresh = () => { listsAt = 0; return sync(); };
const updateList = c => guard(api('PUT', listURL(), { checklist: c }).then(fresh));

async function settings() {
  let css, keys, hooks, all, old, ios;
  try {
    [css, keys, hooks, all, old, ios] = await Promise.all([api('GET', '/custom_css'), api('GET', '/api_keys'), api('GET', '/webhooks'),
      api('GET', '/checklists.json'), api('GET', '/checklists.json?archived=1'), fetch('/static/ios-share.js').then(r => r.text())]);
  } catch (e) { return toast(e.message); }
  const names = new Map([...all, ...old].map(l => [l.id, l.name]));
  const scope = k => [k.read_only ? 'read-only' : k.add_only ? 'add only' : 'full access', k.lists ? k.lists.map(id => names.get(id) || `deleted list ${id}`).join(', ') : 'all lists'].join(' · ');
  const line = (kind, x, text) => `<div class="row"><span>${esc(text)}</span>${kind === 'api_keys' && !x.read_only ? `<button data-ios="${x.id}">Copy iOS script</button>` : ''}<button data-del="${kind}/${x.id}">Delete</button></div>`;
  openDlg(`<h2>Settings</h2>
    <h3>Custom CSS</h3><textarea class="css" spellcheck="false" autofocus></textarea><button data-do="css">Save CSS</button>
    <h3>API keys</h3>${keys.map(k => line('api_keys', k, `${k.name} (${scope(k)})`)).join('')}
    <div class="row"><input id="kname" placeholder="Name, e.g. links page"><select id="kaccess" aria-label="Access"><option value="">Full access</option><option value="read_only">Read-only</option><option value="add_only">Add only</option></select>
      <select id="kscope" aria-label="Lists"><option value="">All lists</option><option value="some">Only…</option></select><button data-do="key">Create</button></div>
    <div id="klists" hidden>${all.map(l => `<label><input type="checkbox" value="${l.id}"> ${esc(l.name)}</label>`).join('')}</div>
    <p class="hint">Add only: can create items, but not read, change or delete any. For sharing from an iPhone, create such a key, copy its iOS script into a new script in the app Scriptable, turn on URLs and Text for the share sheet in the script's settings, then run it once to save the key.</p>
    <h3>Webhooks</h3>${hooks.map(h => line('webhooks', h, h.url + (h.checklist_id ? ` (list ${h.checklist_id})` : ' (all lists)') + (h.last_error ? ` – failing: ${h.last_error}` : ''))).join('')}
    <div class="row"><input id="hurl" placeholder="https://…"><input id="hlist" placeholder="List id, empty = all"><button data-do="hook">Create</button></div>
    <p id="secret"></p><button data-do="logout">Log out</button>`);
  dlg.querySelector('.css').value = css.css;
  $('#kscope').addEventListener('change', e => { $('#klists').hidden = !e.target.value; });
  dlg.querySelectorAll('button:not(.x)').forEach(b => b.addEventListener('click', async () => {
    try {
      if (b.dataset.ios) {
        const k = keys.find(k => k.id === +b.dataset.ios), to = (k.lists || all.map(l => l.id)).filter(id => names.has(id)).map(id => ({ name: names.get(id), id }));
        await navigator.clipboard.writeText(ios.replace("const SERVER = '';", () => `const SERVER = ${JSON.stringify(location.origin)};`).replace('const LISTS = [];', () => `const LISTS = ${JSON.stringify(to)};`));
        return toast('Script copied');
      }
      if (b.dataset.del) { await api('DELETE', '/' + b.dataset.del); return settings(); }
      if (b.dataset.do === 'css') { await api('PUT', '/custom_css', { css: dlg.querySelector('.css').value }); $('link[href^="/custom.css"]').href = '/custom.css?' + Date.now(); return toast('CSS saved'); }
      if (b.dataset.do === 'logout') {
        const out = async () => { await api('DELETE', '/session'); await wipe(); location.href = '/'; };
        return unsent ? confirmDo(`${unsent} changes are not sent yet and will be lost`, 'Log out anyway', () => guard(out())) : await out();
      }
      const key = { name: $('#kname').value };
      if ($('#kaccess').value) key[$('#kaccess').value] = 1;
      if ($('#kscope').value) key.lists = [...dlg.querySelectorAll('#klists :checked')].map(x => +x.value);
      const r = b.dataset.do === 'key' ? await api('POST', '/api_keys', key)
        : await api('POST', '/webhooks', { url: $('#hurl').value.trim(), checklist_id: $('#hlist').value.trim() });
      await settings();
      $('#secret').innerHTML = `Copy this now, it is not shown again:<br><code>${esc(r.key || r.secret)}</code>`;
    } catch (e) { toast(e.message); }
  }));
}

// ---------- item dialogs ----------
function editNote(n) {
  const id = sel, t = tasks.get(id);
  if (!t) return;
  ask(n ? 'Edit note (empty = delete, Shift+Enter = new line)' : 'New note (Shift+Enter = new line)', n ? n.comment : '', v => {
    v = v.trim();
    if (!n && !v) return;
    const note = (nid, text, isNew) => { const op = { kind: 'note', list: list.id, id: rid(id), nid, text, isNew }; replay(op); send(op); };
    if (!n) note(newId(), v, true);
    else { const old = n.comment, nid = n.id; note(nid, v); remember(() => v ? note(rid(nid), old) : note(newId(), old, true)); }
    render();
  }, true);
}
function notes() {
  const ns = tasks.get(sel)?.notes || [];
  if (ns.length < 2) return editNote(ns[0]);
  pick('Edit which note?', async q => ns.filter(n => has(n.comment, q)).map(n => ({ label: n.comment.slice(0, 120), run: () => setTimeout(() => editNote(n)) })));
}
function upload(files, id = sel) {
  if (!tasks.has(id) || !files.length) return;
  for (const f of files) {
    if (f.size > 100 * 2 ** 20) { toast(`${f.name} is larger than 100 MB`); continue; }
    toast(offline ? `${f.name} is sent when there is a connection` : `Uploading ${f.name}…`, offline ? 5000 : 600000);
    send({ kind: 'upload', list: list.id, id, file: f, name: f.name });
  }
}
const itemOf = a => +(a.getAttribute('href').match(/^\/item\/(-?\d+)$/)?.[1] || 0);
function openLinks(del) {
  const t = tasks.get(sel); if (!t) return;
  const files = (t.attachments || []).map(a => ({ label: a.name, hint: 'file', url: a.url, id: a.id }));
  if (del) return files.length ? pick('Delete which file?', async q => files.filter(f => has(f.label, q)).map(f => ({ ...f, run: () => { const op = { kind: 'unfile', list: list.id, id: t.id, file: f.id }; replay(op); send(op); render(); } }))) : toast('No files here');
  const links = [...content.querySelector(`.task[data-id="${t.id}"]`)?.querySelectorAll('.text a, .comments a, .back a') || []].map(a => {
    const to = itemOf(a); return { label: a.textContent, hint: a.closest('.back') ? 'links here' : to ? 'item' : a.href, url: a.href, to };
  });
  const all = [...links, ...files], open = x => x.to ? guard(openItem(x.to)) : window.open(x.url, '_blank', 'noopener');
  if (!all.length) toast('No links here'); else if (all.length === 1) open(all[0]);
  else pick('Open link', async q => all.filter(x => has(x.label + x.hint, q)).map(x => ({ ...x, run: () => open(x) })));
}
const sibling = (parentIfNone) => tasks.has(sel) && sel !== focusId ? [tasks.get(sel).parent_id, sel] : [parentIfNone, 0];

// ---------- keys ----------
// [keys, description, action, "d" = also on the due page]
const actions = [
  ['Enter', 'Add item below (due page: go to item)', () => view === 'due' ? tasks.has(sel) && go(tasks.get(sel).checklist_id, sel) : addNew(...sibling(focusId)), 'd'],
  ['Shift+Enter', 'Add sub-item', () => tasks.has(sel) ? addNew(sel, childrenOf(sel).at(-1) || 0) : addNew(0, 0)],
  ['Alt+Enter', 'Add item above', () => tasks.has(sel) && sel !== focusId ? addNew(tasks.get(sel).parent_id, before(sel)) : addNew(focusId, 0)],
  ['ee F2', 'Edit item', () => startEdit(sel)],
  ['Tab', 'Indent', () => indent(targets().filter(x => x !== focusId))],
  ['Shift+Tab', 'Outdent', () => outdent(targets().filter(x => x !== focusId))],
  ['Ctrl+ArrowUp', 'Move item up', () => tasks.has(sel) && shift(-1)],
  ['Ctrl+ArrowDown', 'Move item down', () => tasks.has(sel) && shift(1)],
  ['Space', 'Complete / reopen', () => complete(1), 'd'],
  ['Shift+Space', 'Invalidate / reopen', () => complete(2), 'd'],
  ['Delete', 'Delete with sub-items', () => { const ids = targets(); marks.clear(); anchor = 0; batch(() => ids.forEach(remove)); }],
  ['uu Ctrl+z', 'Undo', undo, 'd'],
  ['rd', 'Restore deleted items and lists', () => guard(trash()), 'd'],
  ['mm', 'Move to a list or below any item', moveItems],
  ['ft', 'Fetch titles of bare links (item with sub-items)', () => guard(fetchTitles())],
  ['', 'Fetch titles of all bare links in this list', () => guard(fetchTitles(true))],
  ['fp', 'Fetch link previews (item with sub-items)', () => guard(fetchCards())],
  ['', 'Fetch previews of all links in this list', () => guard(fetchCards(true))],
  ['pv', 'Show / hide link previews', () => { localStorage.setItem('cards', localStorage.getItem('cards') === 'off' ? 'on' : 'off'); showCards(); }, 'd'],
  ['tt', 'Tags', () => { const t = tasks.get(sel); t && ask('Tags, separated by commas', Object.keys(t.tags || {}).join(', '), v => setAll('tags', v, 'tags')); }],
  ['ct', 'Clear tags', () => setAll('tags', '', 'tags')],
  ['dd', 'Due date (today, fri, +2w, 24.12., asap)', () => { const t = tasks.get(sel); t && ask('Due: today, tomorrow, fri, +3, +2w, 24.12., asap; empty = none', t.due || '', v => setAll('due', v, 'due_date')); }, 'd'],
  ['cd', 'Clear due date', () => setAll('due', '', 'due_date'), 'd'],
  ['1…9', 'Priority colour, 0 = none', null],
  ['nn', 'Add note', () => editNote()],
  ['en', 'Edit or delete note', notes],
  ['af', 'Attach files', () => tasks.has(sel) && $('#file').click()],
  ['rf', 'Remove attached file', () => openLinks(true)],
  ['ol', 'Open link or file', () => openLinks(), 'd'],
  ['cc Ctrl+c', 'Copy with sub-items', () => { const s = targets().map(x => asText(x)).join(''); if (s) navigator.clipboard.writeText(s).then(() => toast('Copied'), () => toast('Copying was blocked')); }],
  ['ArrowUp', 'Up', () => move(-1), 'd'], ['ArrowDown', 'Down', () => move(1), 'd'],
  ['Shift+ArrowUp', 'Select upwards', () => move(-1, true)], ['Shift+ArrowDown', 'Select downwards', () => move(1, true)],
  ['PageUp', 'Page up', () => move(-15), 'd'], ['PageDown', 'Page down', () => move(15), 'd'],
  ['Home', 'First item', () => move(-1e9), 'd'], ['End', 'Last item', () => move(1e9), 'd'],
  ['ArrowLeft', 'Collapse / to parent', () => { if (childrenOf(sel).length && !folded.has(sel) && sel !== focusId) { folded.add(sel); save(); } else { const p = tasks.get(sel)?.parent_id; if (p && els.has(p)) show(p); } }],
  ['ArrowRight', 'Expand / to first child', () => { if (folded.delete(sel)) save(); else { const k = childrenOf(sel).find(x => els.has(x)); if (k) show(k); } }],
  ['ec', 'Expand / collapse all', () => { const p = [...kids.keys()].filter(Boolean); folded = p.every(x => !folded.has(x)) ? new Set(p) : new Set(); save(); }],
  ['Shift+ArrowRight', 'Focus on item', () => tasks.has(sel) && hoist(sel)],
  ['Shift+ArrowLeft', 'Leave focus', () => { if (focusId) { const f = focusId; hoist(tasks.get(f).parent_id); show(f); } }],
  ['hc', 'Hide / show completed', () => { hideClosed = !hideClosed; save(); }],
  ['/ ff', 'Find in list (words, #tag)', () => { filterBox.focus(); filterBox.select(); }],
  ['cf Escape', 'Clear filter and selection', () => { marks.clear(); anchor = 0; if (query) { query = filterBox.value = ''; render(); show(sel); } }],
  ['ll', 'Go to list or item, new list', switchList, 'd'],
  ['gd', 'Due page', () => goDue(), 'd'],
  ['rl', 'Rename list', () => ask('List name', list.name, v => v.trim() && updateList({ name: v }))],
  ['', 'Archive list', () => confirmDo(`Archive "${list.name}"?`, 'Archive', () => updateList({ archived: 1 }).then(() => home()))],
  ['', 'Archived lists', () => pick('Bring back an archived list', async q => (await loadLists()).filter(l => l.archived && has(l.name, q)).map(l => ({ label: l.name, run: () => guard(api('PUT', `/checklists/${l.id}`, { checklist: { archived: 0 } }).then(fresh).then(() => go(l.id))) }))), 'd'],
  ['', 'Delete list', () => confirmDo(`Delete "${list.name}" with ${tasks.size} items?`, 'Delete list', () => guard(api('DELETE', listURL()).then(fresh).then(() => home())))],
  ['', 'Settings: CSS, API keys, webhooks', settings, 'd'],
  ['?', 'Keyboard shortcuts', help, 'd'],
  ['Shift Shift', 'All commands', palette, 'd'],
];
const usable = a => a[2] && (view === 'due' ? a[3] === 'd' : view === 'list' && list);
const keymap = new Map(actions.flatMap(a => a[0] === 'Shift Shift' ? [] : a[0].split(' ').filter(Boolean).map(k => [k, a])));
function act(a) { if (!usable(a)) return; a[2](); if (view === 'list' && !edit) { render(); content.querySelector('.task.selected')?.scrollIntoView({ block: 'nearest' }); } }
const pretty = k => k.replace(/Arrow/g, '').replace('Up', '↑').replace('Down', '↓').replace('Left', '←').replace('Right', '→');
function help() { openDlg(`<h2>Keyboard shortcuts</h2><div class="keys">${actions.filter(a => a[0]).map(a => `<div><span>${esc(a[1])}</span><span>${a[0] === 'Shift Shift' ? '<kbd>Shift Shift</kbd>' : a[0].split(' ').map(k => `<kbd>${esc(/^(Page|Ctrl)/.test(k) ? k.replace('Arrow', '') : pretty(k))}</kbd>`).join(' ')}</span></div>`).join('')}</div>
  <p>While editing: Enter saves, Shift+Enter starts a new line, Esc cancels. Typed #tag, ^due and !1 are recognised, [[ links to another item. Paste text to add items, paste or drop files to attach them.</p>`); dlg.tabIndex = -1; dlg.focus(); }
function palette() { pick('Commands', async q => actions.filter(a => usable(a) && a[2] !== palette && has(a[1], q)).map(a => ({ label: a[1], hint: pretty(a[0]), run: () => setTimeout(() => act(a)) }))); }

let typed = '', typedAt = 0, shiftAt = 0;
const starts = p => [...keymap.keys()].some(k => k.length === 2 && /^[a-z]{2}$/.test(k) && k[0] === p);
addEventListener('keydown', e => {
  if (e.isComposing || dlg.open || view === 'login' || e.target.closest?.('input,textarea')) return;
  if (e.key === 'Shift') { if (!e.repeat) { const t = Date.now(); if (t - shiftAt < 350) { shiftAt = 0; palette(); } else shiftAt = t; } return; }
  shiftAt = 0;
  if (e.target.closest?.('button,a') && (e.key === 'Enter' || e.key === ' ' || e.key === 'Tab')) return;
  if (['Control', 'Alt', 'Meta'].includes(e.key)) return;
  const ctrl = e.ctrlKey || e.metaKey;
  if (ctrl && e.key.toLowerCase() === 'c' && String(getSelection())) return; // a normal text copy
  const plain = !ctrl && !e.altKey && e.key.length === 1 && e.key !== ' ';
  if (plain) {
    const k = e.key.toLowerCase();
    if (typed && Date.now() - typedAt < 1000 && keymap.has(typed + k)) { const a = keymap.get(typed + k); typed = ''; e.preventDefault(); return act(a); }
    typed = '';
    if (/^[0-9]$/.test(k) && view === 'list') { e.preventDefault(); return setAll('priority', +k, 'priority'); }
    if (keymap.has(e.key)) { e.preventDefault(); return act(keymap.get(e.key)); }
    if (starts(k)) { typed = k; typedAt = Date.now(); }
    return;
  }
  typed = '';
  const name = (ctrl ? 'Ctrl+' : '') + (e.altKey ? 'Alt+' : '') + (e.shiftKey ? 'Shift+' : '') + (e.key === ' ' ? 'Space' : e.key);
  const a = keymap.get(name);
  if (a && usable(a)) { e.preventDefault(); act(a); }
});
addEventListener('keyup', e => { if (e.key !== 'Shift') shiftAt = 0; });

filterBox.addEventListener('input', () => { query = filterBox.value; if (view === 'list') { render(); const first = rows.find(id => !els.get(id).classList.contains('context')); if (query && first) show(first); } });
filterBox.addEventListener('keydown', e => {
  if (e.key === 'Escape') { filterBox.value = query = ''; render(); }
  if (['Escape', 'Enter', 'ArrowDown'].includes(e.key)) { e.preventDefault(); e.stopPropagation(); content.focus({ preventScroll: true }); if (sel) show(sel); }
});
document.querySelector('.topbar').addEventListener('click', e => ({ lists: switchList, due: goDue, help, settings }[e.target.dataset.act]?.()));
let tapped = 0;
content.addEventListener('mousedown', e => {
  const el = e.target.closest('.task'); tapped = el && touch && !edit && sel === +el.dataset.id ? sel : 0;
  if (!el || e.target.closest('a,textarea')) return;
  if (e.target.matches('.bullet')) { e.preventDefault(); const id = +el.dataset.id; folded.has(id) ? folded.delete(id) : folded.add(id); save(); return render(); }
  if (edit) finish(true);
  clearMarks(); show(+el.dataset.id);
});
// On touch screens a tap on the selected item edits it.
content.addEventListener('click', e => { const a = e.target.closest('a'), to = a && itemOf(a); if (to) { e.preventDefault(); return guard(openItem(to)); } if (tapped && view === 'list' && !edit && !e.target.closest('a,.bullet')) startEdit(tapped); });
content.addEventListener('dblclick', e => { const el = e.target.closest('.task'); if (el && view === 'list' && !e.target.closest('a,textarea,.bullet')) startEdit(+el.dataset.id); });
$('#file').addEventListener('change', e => { upload([...e.target.files]); e.target.value = ''; });
addEventListener('dragover', e => e.preventDefault());
addEventListener('drop', e => { e.preventDefault(); const el = e.target.closest?.('.task'); if (el && view === 'list') upload([...e.dataTransfer.files], +el.dataset.id); });
addEventListener('paste', e => {
  if (view !== 'list' || dlg.open || e.target === filterBox) return;
  const files = [...e.clipboardData.files];
  if (files.length && !(edit && edit.isNew)) { e.preventDefault(); return upload(files, edit ? edit.id : sel); }
  if (edit) return;
  const text = e.clipboardData.getData('text/plain'); if (!text.trim()) return;
  e.preventDefault();
  const [parent, after] = sibling(focusId);
  send({ kind: 'import', list: list.id, parent, after, text });
  if (offline) toast('The pasted items appear when there is a connection');
});
function imported(op, ts) {
  if (ts[0]) sel = ts[0].id;
  const ids = ts.filter(t => t.parent_id === rid(op.parent)).map(t => t.id); undoStack.push(ids.map(id => () => tasks.has(id) && remove(id)));
}

// ---------- pages ----------
let nav = 0; // counts page changes, so that a slow one does not replace a newer one
function reset(v) { if (edit) finish(true); view = v; query = filterBox.value = ''; marks.clear(); undoStack = []; focusId = 0; nav++; els.clear(); content.textContent = ''; document.body.id = v; }
async function openList(id, { task = 0 } = {}) {
  const n = ++nav, [tree, b] = await Promise.all([loadTree(id), loadBacks(), loadCards()]);
  if (n !== nav) return;
  if (!tree.list) { toast('This list does not exist'); return home(); }
  reset('list'); ({ tasks, kids, list } = tree); backs = b;
  document.body.id = 'list_' + id;
  const st = JSON.parse(localStorage.getItem('list' + id) || '{}'); folded = new Set((st.folded || []).map(rid)); hideClosed = st.hideClosed ?? true;
  localStorage.setItem('last', id);
  sel = 0; task = rid(task);
  if (tasks.has(task)) { if (tasks.get(task).status) hideClosed = false; focusId = childrenOf(task).length ? task : tasks.get(task).parent_id; sel = task; }
  render(); if (sel) show(sel); content.focus({ preventScroll: true });
}
async function leave() { if (edit) finish(true); await saved; }
async function go(id, task) { await leave(); history.pushState(null, '', `/checklists/${id}` + (task ? '#' + task : '')); await openList(id, { task }); }
async function home() {
  await leave();
  const ls = (await loadLists()).filter(l => !l.archived), last = +localStorage.getItem('last'), l = ls.find(x => x.id === last) || ls[0];
  if (l) { history.replaceState(null, '', `/checklists/${l.id}`); return openList(l.id); }
  reset('due'); list = null; $('#title').textContent = 'Lists'; content.innerHTML = '<p class="info">No lists yet. Press ll to create one.</p>'; content.focus();
}
async function goDue(push = true) {
  await leave();
  const n = push ? ++nav : nav;
  const ls = (await loadLists()).filter(l => !l.archived), names = new Map(ls.map(l => [l.id, l.name]));
  await loadCards();
  const b = await loadBacks(), ts = (await loadAll('due')).filter(t => t.due && !t.status && names.has(t.checklist_id));
  if (n !== nav) return;
  if (push) history.pushState(null, '', '/due');
  const keep = view === 'due' ? [undoStack, sel, rows, [...tasks]] : [[], 0, [], []];
  reset('due'); backs = b; document.title = $('#title').textContent = 'Due'; list = null; undoStack = keep[0];
  tasks = new Map([...keep[3], ...ts.map(t => [t.id, { ...t, parent_id: 0 }])]); // finished ones stay known for undo
  kids = new Map(); rows = [];
  for (const [cls, title] of [['dueOverdue', 'Overdue'], ['dueToday', 'Today'], ['dueAsap', 'ASAP'], ['dueFuture', 'Later']]) {
    const part = ts.filter(t => dueClass(t) === cls).sort((a, b) => a.due < b.due ? -1 : 1);
    if (!part.length) continue;
    content.insertAdjacentHTML('beforeend', `<h2 class="section ${cls}">${title}</h2>` + part.map(t => `<div class="task ${cls}" style="--d:0" data-id="${t.id}">${rowHTML(t)}<span class="tag listName">${esc(names.get(t.checklist_id) || '')}</span></div>`).join(''));
    rows.push(...part.map(t => t.id));
  }
  if (!rows.length) content.innerHTML = '<p class="info">Nothing is due.</p>';
  content.focus({ preventScroll: true });
  const next = rows.includes(keep[1]) ? keep[1] : rows[Math.min(Math.max(keep[2].indexOf(keep[1]), 0), rows.length - 1)];
  if (next) show(next);
}
function showLogin() {
  reset('login'); document.title = 'Lists'; $('#title').textContent = 'Lists'; $('.topbar').hidden = true; closeDlg();
  content.innerHTML = '<form class="login"><input name="username" autocomplete="username" placeholder="Username" required><input name="password" type="password" autocomplete="current-password" placeholder="Password" required><button>Log in</button></form>';
  const f = content.querySelector('form'); f.username.focus();
  f.addEventListener('submit', async e => { e.preventDefault(); try { await api('POST', '/session', { username: f.username.value, password: f.password.value }); 
    await fetch('/custom.css?' + Date.now()).catch(() => {}); location.reload(); } catch (err) { toast(err.message); } });
}
async function route() {
  await leave();
  const m = location.pathname.match(/^\/checklists\/(\d+)/), h = rid(+location.hash.slice(1));
  if (location.pathname === '/due') return goDue(false);
  const item = location.pathname.match(/^\/item\/(\d+)$/);
  if (item) { history.replaceState(null, '', '/'); await openItem(+item[1]); return view === 'start' ? home() : undefined; }
  if (!m) return home();
  if (view === 'list' && list && list.id === +m[1]) return hoist(tasks.has(h) ? h : 0, false);
  return openList(+m[1], { task: h });
}
addEventListener('popstate', route);

// ---------- touch ----------
const bar = $('#bar');
bar.addEventListener('pointerdown', e => e.preventDefault()); // keeps the keyboard and the edited item
bar.addEventListener('click', e => {
  const b = e.target.closest('button'); if (!b) return;
  if (b.dataset.act) return ({ more: palette })[b.dataset.act]();
  const k = b.dataset.key;
  if (edit && (k === 'Tab' || k === 'Shift+Tab')) { const ta = edit.el; (k === 'Tab' ? indent : outdent)([edit.id]); render(); return ta.focus(); }
  if (edit) finish(true);
  act(keymap.get(k));
});
// Stay above the on-screen keyboard.
if (touch && window.visualViewport) {
  const v = visualViewport, at = () => { bar.style.bottom = Math.max(0, innerHeight - v.height - v.offsetTop) + 'px'; };
  v.addEventListener('resize', at); v.addEventListener('scroll', at);
}

const showCards = () => document.documentElement.classList.toggle('nocards', localStorage.getItem('cards') === 'off');

// ---------- start ----------
showCards();
if (navigator.serviceWorker) {
  const had = navigator.serviceWorker.controller; // null on the first visit
  navigator.serviceWorker.register('/sw.js').catch(() => {});
  navigator.serviceWorker.addEventListener('controllerchange', () => { if (!had) return; if (edit || dlg.open) toast('A new version is ready, reload the page'); else location.reload(); });
}
navigator.storage?.persist?.();
boot().catch(e => { content.innerHTML = '<p class="info"></p>'; content.firstChild.textContent = 'This browser cannot store the lists: ' + e.message; });
