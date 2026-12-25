// Saves every entry of simon-frey.com/links/category/reads to CrossPaper, so it
// shows up in the next edition on the X4. Runs as a sidecar of the crosspoint
// pod and talks to the server on localhost.
//
// Saving a URL twice puts it back into the next edition, so the URLs already
// sent are kept in STATE_FILE on the data volume. A page CrossPaper can't read
// (422) is tried again on the next runs, up to MAX_TRIES, then skipped.
import { createHash } from 'node:crypto';
import { readFileSync, renameSync, writeFileSync } from 'node:fs';

const SOURCE = process.env.READS_URL ?? 'https://simon-frey.com/links/category/reads';
const API = process.env.CROSSPOINT_API ?? 'http://127.0.0.1:8080/api/v1';
const STATE_FILE = process.env.STATE_FILE ?? '/data/reads-sync.json';
const INTERVAL_MS = Number(process.env.INTERVAL_MINUTES ?? 30) * 60_000;
const MAX_TRIES = 3;
const USER = process.env.CP_USERNAME ?? '';
const KEY = createHash('md5').update(process.env.CP_PASSWORD ?? '').digest('hex');

const log = (msg) => console.log(`${new Date().toISOString()} ${msg}`);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

function loadState() {
  try { return JSON.parse(readFileSync(STATE_FILE, 'utf8')); } catch { return { done: {}, failed: {} }; }
}

function saveState(state) {
  writeFileSync(`${STATE_FILE}.tmp`, JSON.stringify(state, null, 1));
  renameSync(`${STATE_FILE}.tmp`, STATE_FILE);
}

const decode = (s) => s.replace(/&amp;/g, '&').replace(/&quot;/g, '"').replace(/&#0?39;/g, "'").replace(/&lt;/g, '<').replace(/&gt;/g, '>');

async function readsUrls() {
  const res = await fetch(SOURCE, { headers: { 'user-agent': 'crosspoint-reads-sync' } });
  if (!res.ok) throw new Error(`${SOURCE} answered ${res.status}`);
  const html = await res.text();
  const urls = [...html.matchAll(/<article class="entry"[^>]*\sdata-url="([^"]+)"/g)].map((m) => decode(m[1]));
  if (urls.length === 0) throw new Error(`no entries found on ${SOURCE}`);
  return [...new Set(urls)].reverse(); // the page is newest first; save oldest first
}

async function saveArticle(url) {
  const res = await fetch(`${API}/newspaper/articles`, {
    method: 'POST',
    headers: { 'content-type': 'application/json', 'x-auth-user': USER, 'x-auth-key': KEY },
    body: JSON.stringify({ url }),
  });
  const body = await res.json().catch(() => ({}));
  return { status: res.status, body };
}

async function run() {
  const state = loadState();
  const urls = await readsUrls();
  const todo = urls.filter((u) => !state.done[u] && (state.failed[u] ?? 0) < MAX_TRIES);
  log(`${urls.length} reads, ${todo.length} to save`);
  for (const url of todo) {
    let r;
    try { r = await saveArticle(url); } catch (e) { log(`server not reachable: ${e.message}`); return; }
    if (r.status === 401 || r.status === 403) { log(`login rejected (${r.status}), check crosspoint-secrets`); return; }
    if (r.status >= 200 && r.status < 300) {
      state.done[url] = new Date().toISOString();
      delete state.failed[url];
      log(`saved ${url} (${r.body.title ?? ''})`);
    } else if (r.status === 422) {
      state.failed[url] = (state.failed[url] ?? 0) + 1;
      log(`failed ${url} (${state.failed[url]}/${MAX_TRIES}): ${r.body.message ?? ''}`);
    } else {
      log(`unexpected ${r.status} for ${url}, trying again next run`);
    }
    saveState(state);
    await sleep(1000);
  }
}

if (!USER) {
  log('no account configured, idle');
  setInterval(() => {}, 1 << 30);
} else {
  await sleep(15_000); // let the server start
  for (;;) {
    await run().catch((e) => log(`run failed: ${e.message}`));
    await sleep(INTERVAL_MS);
  }
}
