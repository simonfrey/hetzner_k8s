'use strict';
// Everything the page shows comes from a copy in IndexedDB: what the server had
// at the last sync ("base"), plus the changes it does not have yet ("ops").
// A change is stored before it is sent, so closing the page loses nothing.
//
//   tasks, lists   the base, up to the server's revision meta.rev
//   ops            changes in order; done = sent, but not yet part of the base
//   ids            temporary id (below 0) -> id from the server
//   previews       cards of links, by address
//   meta           rev, at (time of the last sync), lost (texts that were refused),
//                  prev (rev of the last preview)

const real = new Map(); // same as ids
const rid = id => real.get(id) ?? id;
const newId = () => -(Date.now() * 1000 + Math.floor(Math.random() * 1000));

// ---------- database ----------
let conn = null;
function openDB() {
  return conn ||= new Promise((ok, no) => {
    const r = indexedDB.open('lists', 3);
    r.onupgradeneeded = e => {
      if (e.oldVersion < 1) {
        const t = r.result.createObjectStore('tasks', { keyPath: 'id' });
        t.createIndex('list', 'checklist_id'); t.createIndex('due', 'due');
        r.result.createObjectStore('lists', { keyPath: 'id' });
        r.result.createObjectStore('ops', { keyPath: 'n', autoIncrement: true });
        r.result.createObjectStore('ids'); r.result.createObjectStore('meta');
      }
      if (e.oldVersion < 2) r.transaction.objectStore('tasks').createIndex('links', 'link_ids', { multiEntry: true });
      if (e.oldVersion < 3) r.result.createObjectStore('previews', { keyPath: 'url' });
    };
    r.onblocked = () => toast('Please close the other tabs with Lists, they still use the old version', 60000);
    r.onsuccess = () => { r.result.onclose = () => { conn = null; }; r.result.onversionchange = () => { r.result.close(); conn = null; }; ok(r.result); };
    r.onerror = () => { conn = null; no(r.error); };
  });
}
// Runs f(store, ...) in one transaction. Resolves with the results of the
// requests that f returns, once everything is written.
async function tx(names, mode, f, again = true) {
  let t;
  try { t = (await openDB()).transaction(names, mode); }
  catch (e) { conn = null; if (again) return tx(names, mode, f, false); throw e; } // iOS drops connections in the background
  const end = new Promise((ok, no) => { t.oncomplete = ok; t.onabort = () => no(t.error || new Error('Storing failed')); });
  const rs = f(...names.map(n => t.objectStore(n))) || [];
  await end;
  return rs.map(r => r.result);
}

// ---------- server ----------
// offline: no usable answer, try again later. Otherwise the server has refused.
async function api(method, path, body, op) {
  const o = { method, headers: { Accept: 'application/json' } };
  if (op) o.headers['X-Op-Id'] = op;
  if (body instanceof FormData) o.body = body;
  else if (body) { o.body = JSON.stringify(body); o.headers['Content-Type'] = 'application/json'; }
  const offline = () => Object.assign(new Error('No connection to the server'), { offline: true });
  let r, v;
  try {
    o.signal = AbortSignal.timeout(body instanceof FormData ? 900000 : path.startsWith('/changes') ? 180000 : 30000);
    r = await fetch(path, o);
    if (!/^application\/json/.test(r.headers.get('Content-Type'))) throw offline(); // a proxy or a hotel login page
    v = await r.json();
  } catch { throw offline(); }
  if (r.status >= 502 || r.status === 429) throw offline();
  if (!r.ok) throw Object.assign(new Error(v.error || 'HTTP ' + r.status), { status: r.status });
  return v;
}

// ---------- changes ----------
const others = new BroadcastChannel('lists'); // other tabs with this page
let saved = Promise.resolve(); // done when all changes so far are stored
let version = 0;               // counts changes made in this tab
let unsent = 0, offline = false;

function send(op) {
  version++; unsent++;
  op = { op: crypto.randomUUID(), ...op };
  saved = saved.then(() => tx(['ops'], 'readwrite', s => { s.add(op); }))
    .then(() => others.postMessage({ changed: 1 }), e => toast('This device cannot store the change: ' + e.message, 60000));
  status();
  if (view === 'due') refresh();
  sync();
}

// Makes a change to the tree in tasks and kids. Also used to put the changes the
// server does not have yet on top of the base again, so a repeat must do no harm.
function replay(op, list) {
  const id = rid(op.id), t = tasks.get(id);
  const insert = (parent, first) => {
    for (const x of op.items) tasks.set(rid(x.id), { ...structuredClone(x), id: rid(x.id), parent_id: rid(x.parent_id), checklist_id: list });
    const top = tasks.get(id);
    top.parent_id = parent && tasks.has(parent) ? parent : 0;
    if (first) top.ord = Math.min(2048, ...childrenOf(top.parent_id).map(x => tasks.get(x).ord)) - 1024;
    rebuild(); rollUp(top.parent_id);
  };
  switch (op.kind) {
    case 'create': {
      if (t || op.list !== list) return;
      const parent = tasks.has(rid(op.parent)) ? rid(op.parent) : 0;
      tasks.set(id, { ...blank(id, list), ...structuredClone(op.local) }); attach(id, parent, rid(op.after)); return rollUp(parent);
    }
    case 'put': if (t) Object.assign(t, structuredClone(op.local)); return;
    case 'place': {
      const parent = rid(op.parent);
      if (!t || (parent && !tasks.has(parent)) || subtree(id).includes(parent)) return;
      const from = t.parent_id;
      detach(id); attach(id, parent, rid(op.after)); rollUp(from); return rollUp(parent);
    }
    case 'status': if (t) { for (const x of subtree(id)) tasks.get(x).status = op.status; rollUp(t.parent_id); } return;
    case 'delete': if (t) forget(id); return;
    case 'restore': if (!t && op.list === list) insert(rid(op.items[0].parent_id)); return;
    case 'move': if (t && op.list === list) forget(id); else if (!t && op.to === list) insert(rid(op.parent || 0), true); return;
    case 'note': {
      if (!t) return;
      const ns = t.notes ||= [], nid = rid(op.nid), i = ns.findIndex(n => n.id === nid);
      if (op.isNew) { if (i < 0) ns.push({ id: nid, comment: op.text }); }
      else if (i >= 0) { if (op.text) ns[i] = { ...ns[i], comment: op.text }; else ns.splice(i, 1); }
      return;
    }
    case 'unfile': if (t) t.attachments = (t.attachments || []).filter(a => a.id !== op.file);
  }
}

// Links in a text may still have the temporary id of an item.
const realLinks = s => s && s.replace(/\]\(\/item\/(-\d+)\)/g, (m, id) => `](/item/${rid(+id)})`);
function request(op) {
  const all = `/checklists/${op.list}/tasks`, one = `${all}/${rid(op.id)}`;
  switch (op.kind) {
    case 'create': return ['POST', all, { task: { content: realLinks(op.content), parent_id: rid(op.parent) }, after_id: rid(op.after), parse: true }];
    case 'put': return ['PUT', one, op.body.task.content ? { ...op.body, task: { ...op.body.task, content: realLinks(op.body.task.content) } } : op.body];
    case 'place': return ['PUT', one, { task: { parent_id: rid(op.parent) }, after_id: rid(op.after) }];
    case 'status': return ['POST', `${one}/${['reopen', 'close', 'invalidate'][op.status]}`];
    case 'delete': return ['DELETE', one];
    case 'restore': return ['POST', one + '/restore'];
    case 'move': return ['POST', one + '/move', { to_checklist_id: op.to, parent_id: rid(op.parent || 0) }];
    case 'note': return op.isNew ? ['POST', one + '/comments', { comment: { comment: op.text } }]
      : [op.text ? 'PUT' : 'DELETE', `${one}/comments/${rid(op.nid)}`, op.text ? { comment: { comment: op.text } } : null];
    case 'unfile': return ['DELETE', `${one}/attachments/${op.file}`];
    case 'import': return ['POST', `/checklists/${op.list}/import`, { import_content: realLinks(op.text), parent_id: rid(op.parent), after_id: rid(op.after) }];
    case 'upload': { const d = new FormData(); d.append('file', op.file, op.name); return ['POST', one + '/attachments', d]; }
  }
}

async function sendOne(op) {
  let r;
  try { r = await api(...request(op), op.op); }
  catch (e) {
    if (e.offline || e.status === 401) throw e;
    if (e.status === 500 && (op.tries = (op.tries || 0) + 1) < 5) { await tx(['ops'], 'readwrite', s => { s.put(op); }); throw Object.assign(e, { offline: true }); }
    // The place of a new text is gone, so put it at the end of the list.
    if ((op.kind === 'create' || op.kind === 'import' || op.kind === 'move') && op.parent) { Object.assign(op, { parent: 0, after: -1 }); return tx(['ops'], 'readwrite', s => { s.put(op); }); }
    const text = op.kind === 'create' ? op.content : op.kind === 'put' ? op.body.task.content : op.kind === 'upload' ? 'File ' + op.name : op.text;
    const [lost] = await tx(['meta'], 'readonly', m => [m.get('lost')]);
    await tx(['ops', 'meta'], 'readwrite', (s, m) => { s.delete(op.n); if (text) m.put([...(lost || []), `${text} (${e.message})`], 'lost'); });
    if (!text && op.kind !== 'delete') toast('One change was not possible any more: ' + e.message);
    refused = true;
    return;
  }
  const ids = op.kind === 'create' ? [op.id, r.id] : op.kind === 'note' && op.isNew ? [op.nid, r.id] : null;
  if (ids) real.set(...ids);
  if (op.kind === 'upload') delete op.file;
  await tx(['ops', 'ids'], 'readwrite', (s, i) => { s.put({ ...op, done: true }); if (ids) i.put(ids[1], ids[0]); });
  if (ids) others.postMessage({ ids });
  if (op.kind === 'create') adopt(op.id, r);
  if (op.kind === 'upload') toast(`${op.name} attached`);
  if (op.kind === 'import' && view === 'list' && list.id === op.list) imported(op, r);
}

// ---------- sync ----------
let running = null, again = false, refused = false, listsAt = 0;
function sync() {
  if (view === 'login') return Promise.resolve();
  if (running) { again = true; return running; }
  const loop = async () => { do { again = false; await navigator.locks.request('sync', cycle); } while (again && !offline && view !== 'login'); };
  return running = loop().catch(e => toast('Sync failed: ' + e.message)).finally(() => { running = null; });
}
async function cycle() {
  await saved;
  try {
    for (;;) {
      const [ops] = await tx(['ops'], 'readonly', s => [s.getAll()]), open = ops.filter(o => !o.done);
      unsent = open.length; if (!offline) status();
      if (!open.length) break;
      await sendOne(open[0]);
    }
    await fetchBase();
    offline = false;
  } catch (e) {
    if (e.status === 401) { status(''); return showLogin(); } // the changes stay stored
    if (!e.offline) throw e;
    offline = true;
  }
  status();
}
async function fetchBase() {
  const [ops, rev = 0, at = 0, prev = 0] = await tx(['ops', 'meta'], 'readonly', (s, m) => [s.getAll(), m.get('rev'), m.get('at'), m.get('prev')]);
  const done = ops.filter(o => o.done).map(o => o.n); // the answer below includes them
  // The server forgets deleted items after 30 days, and a restored backup is older than this copy.
  let since = Date.now() - at > 25 * 86400e3 ? 0 : rev;
  if (!since) status('Loading…');
  let c = await api('GET', `/changes.json?since=${since}`);
  if (c.rev < since) c = await api('GET', `/changes.json?since=${since = 0}`);
  let ls = null;
  if (c.rev !== rev || Date.now() - listsAt > 60000) { ls = (await Promise.all([api('GET', '/checklists.json'), api('GET', '/checklists.json?archived=1')])).flat(); listsAt = Date.now(); }
  const allCards = !since || !prev, cards = allCards || c.rev !== rev ? await api('GET', `/previews.json?since=${allCards ? 0 : prev}`) : [];
  await tx(['tasks', 'lists', 'ops', 'meta', 'previews'], 'readwrite', (t, l, s, m, p) => {
    if (allCards) p.clear();
    for (const x of cards) p.put(x);
    if (allCards || c.rev !== rev) m.put(Math.max(c.rev, cards.at(-1)?.rev || 0), 'prev');
    if (!since) t.clear();
    for (const x of c.tasks) t.put(x);
    for (const x of c.removed) t.delete(x);
    if (ls) {
      const keep = new Set(ls.map(x => x.id)), old = l.getAllKeys();
      old.onsuccess = () => {
        for (const id of old.result) if (!keep.has(id)) { l.delete(id); const ks = t.index('list').getAllKeys(id); ks.onsuccess = () => ks.result.forEach(k => t.delete(k)); }
        for (const x of ls) l.put(x);
      };
    }
    for (const n of done) s.delete(n);
    m.put(c.rev, 'rev'); m.put(Date.now(), 'at');
  });
  if (c.tasks.length || c.removed.length || done.length || c.rev !== rev || refused) { refused = false; others.postMessage({ changed: 1 }); refresh(); }
  showLost();
}
function status(s) { $('#sync').textContent = s ?? (offline ? (unsent ? `Offline · ${unsent} to send` : 'Offline') : unsent ? 'Saving…' : ''); }

// ---------- reading ----------
// Runs f with t as the tree that the functions for changing it work on.
function withTree(t, f) {
  const old = [tasks, kids];
  tasks = t; kids = new Map();
  try { f(); return { tasks, kids }; } finally { [tasks, kids] = old; }
}
// Address -> card. Also read by the due page.
async function loadCards() { const [ps] = await tx(['previews'], 'readonly', p => [p.getAll()]); cards = new Map(ps.map(p => [p.url, p])); }
async function loadTree(id) {
  await saved;
  const [ts, ops, l] = await tx(['tasks', 'ops', 'lists'], 'readonly', (t, s, ls) => [t.index('list').getAll(id), s.getAll(), ls.get(id)]);
  const tree = withTree(new Map(ts.map(t => [t.id, t])), () => { rebuild(); for (const op of ops) if (op.list === id || op.to === id) replay(op, id); });
  return { ...tree, list: l };
}
const loadLists = async () => (await tx(['lists'], 'readonly', l => [l.getAll()]))[0].sort((a, b) => a.updated_at < b.updated_at ? 1 : -1);
// Items of all lists. index 'due' or 'links': only those that may have a due
// date or a link to an item, plus some others.
async function loadAll(index) {
  await saved;
  const [ts, ops] = await tx(['tasks', 'ops'], 'readonly', (t, s) => [index ? t.index(index).getAll() : t.getAll(), s.getAll()]);
  const touched = new Set(ops.flatMap(o => o.to ? [o.list, o.to] : [o.list])), out = ts.filter(t => !touched.has(t.checklist_id));
  for (const id of touched) for (const t of (await loadTree(id)).tasks.values()) out.push(t);
  return index === 'links' ? [...new Map(out.map(t => [t.id, t])).values()] : out; // that index has an entry for each link
}
// Item id -> the items that link to it.
async function loadBacks() {
  const m = new Map();
  for (const t of await loadAll('links')) {
    const text = [t.content, ...(t.notes || []).map(n => n.comment)].join('\n');
    for (const id of new Set([...text.matchAll(/\]\(\/item\/(-?\d+)\)/g)].map(x => rid(+x[1]))))
      if (id !== t.id) m.set(id, [...(m.get(id) || []), { id: t.id, text: plain(t.content).slice(0, 80) }]);
  }
  return m;
}

// Shows the current list or the due page again from the stored copy.
let queued = null, last = Promise.resolve();
function refresh() { return queued ||= last = last.then(() => { queued = null; return view === 'due' ? goDue(false) : view === 'list' ? reload() : view === 'start' ? route() : null; }).catch(e => toast(e.message)); }
async function reload() {
  const id = list.id;
  let v, tree, b;
  do { v = version; [tree, b] = await Promise.all([loadTree(id), loadBacks(), loadCards()]); if (view !== 'list' || list.id !== id) return; } while (v !== version);
  if (!tree.list) return home();
  const n = edit && edit.isNew && tasks.get(edit.id), after = n && before(edit.id); // a new item without text yet
  ({ tasks, kids, list } = tree); backs = b;
  if (n) { n.parent_id = rid(n.parent_id); tasks.set(n.id, n); attach(n.id, tasks.has(n.parent_id) ? n.parent_id : 0, rid(after)); }
  sel = rid(sel); anchor = rid(anchor); focusId = rid(focusId); marks = new Set([...marks].map(rid)); folded = new Set([...folded].map(rid));
  render();
}

others.onmessage = e => {
  if (e.data.ids) { real.set(...e.data.ids); adopt(e.data.ids[0], { id: e.data.ids[1] }); }
  if (e.data.changed) refresh();
  if (e.data.reload) location.reload();
};

async function showLost() {
  const [lost] = await tx(['meta'], 'readonly', m => [m.get('lost')]);
  if (!lost || dlg.open || edit) return;
  openDlg('<h2>The server refused these</h2><p>Their list or item was probably deleted in the meantime.</p><textarea readonly></textarea><div class="row"><button data-x="copy">Copy</button><button data-x="drop">Discard</button></div>');
  dlg.querySelector('textarea').value = lost.join('\n');
  dlg.addEventListener('click', async function f(e) {
    if (!e.target.dataset.x) return;
    if (e.target.dataset.x === 'copy') return navigator.clipboard.writeText(lost.join('\n')).then(() => toast('Copied'));
    dlg.removeEventListener('click', f);
    await tx(['meta'], 'readwrite', m => { m.delete('lost'); }); closeDlg();
  });
}

// Removes everything of this account from the device.
async function wipe() {
  localStorage.clear();
  await tx(['tasks', 'lists', 'ops', 'ids', 'meta', 'previews'], 'readwrite', (...s) => { s.forEach(x => x.clear()); });
  if (window.caches) await caches.delete('user');
  others.postMessage({ reload: 1 });
}

async function boot() {
  const [keys, vals] = await tx(['ids'], 'readonly', s => [s.getAllKeys(), s.getAll()]);
  keys.forEach((k, i) => real.set(k, vals[i]));
  const [rev] = await tx(['meta'], 'readonly', m => [m.get('rev')]);
  if (rev === undefined) {
    content.innerHTML = '<p class="info">Loading your lists…</p>';
    await sync();
    if (view === 'start' && offline) content.innerHTML = '<p class="info">No connection, and nothing is stored on this device yet.</p>';
    return; // the first sync has shown the page
  }
  await route(); sync();
}
setInterval(() => { if (!document.hidden) sync(); }, 10000);
addEventListener('online', sync);
addEventListener('focus', () => sync());
document.addEventListener('visibilitychange', () => { if (!document.hidden) sync(); });

// ---------- typed #tags, ^due and !priority, as in syntax.go ----------
// The server decides; this only shows the result without waiting for it.
function parseDue(s, today = new Date()) { // '' = none, null = not understood
  s = s.trim().replace(/^\^/, '').replace(/^"|"$/g, '').trim().toLowerCase();
  const add = (d, m = 0, y = 0) => isoDay(new Date(today.getFullYear() + y, today.getMonth() + m, today.getDate() + d));
  const named = { '': '', none: '', no: '', asap: 'ASAP', today: add(0), tomorrow: add(1), tom: add(1), yesterday: add(-1), 'next week': add(7), 'next month': add(0, 1) };
  if (Object.hasOwn(named, s)) return named[s];
  const months = ['jan', 'feb', 'mar', 'apr', 'may', 'jun', 'jul', 'aug', 'sep', 'oct', 'nov', 'dec'];
  const date = (y, m, d) => { const x = new Date(y ?? today.getFullYear(), m - 1, d); if (x.getMonth() !== m - 1 || m < 1) return null; if (y === undefined && isoDay(x) < isoDay(today)) x.setFullYear(x.getFullYear() + 1); return isoDay(x); };
  let m;
  if (m = s.match(/^(\d{4})([/-])(\d\d?)\2(\d\d?)$/)) return date(+m[1], +m[3], +m[4]);
  if (m = s.match(/^(\d\d?)\.(\d\d?)\.(\d{4})?$/) || s.match(/^(\d\d?)\.(\d\d?)$/)) return date(m[3] ? +m[3] : undefined, +m[2], +m[1]);
  if (m = s.match(/^([a-z]{3}) (\d\d?)(?:,? (\d{4}))?$/)) if (months.includes(m[1])) return date(m[3] ? +m[3] : undefined, months.indexOf(m[1]) + 1, +m[2]);
  if (m = s.match(/^(\d\d?) ([a-z]{3})(?: (\d{4}))?$/)) if (months.includes(m[2])) return date(m[3] ? +m[3] : undefined, months.indexOf(m[2]) + 1, +m[1]);
  const day = s.length >= 3 ? ['sunday', 'monday', 'tuesday', 'wednesday', 'thursday', 'friday', 'saturday'].findIndex(d => d.startsWith(s)) : -1;
  if (day >= 0) return add((day - today.getDay() + 7) % 7 || 7);
  if (m = s.match(/^\+\s*(\d{1,4})\s*([dwmy]?)$/)) { const n = +m[1]; return m[2] === 'w' ? add(7 * n) : m[2] === 'm' ? add(0, n) : m[2] === 'y' ? add(0, 0, n) : add(n); }
  return null;
}
function smart(text, t) { // the fields of item t after text was typed for it
  const out = {}, tags = { ...t.tags };
  let s = text.replace(/(^|\s)#(\p{L}[\p{L}\p{N}_:-]*)/gu, (m, a, x) => { tags[x] = false; out.tags = tags; return a; });
  s = s.replace(/(^|\s)\^("[^"]+"|\S+)/g, (m, a, x) => { const d = parseDue(x); if (d === null) return m; out.due = d || null; return a; });
  s = s.replace(/(^|\s)!([1-9])(\s|$)/g, (m, a, x) => { out.priority = +x; return a; });
  out.content = Object.keys(out).length ? s.split('\n').map(l => l.trimEnd()).join('\n').trim() : text;
  return out;
}
