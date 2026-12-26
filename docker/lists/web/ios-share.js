// Share links and text from iOS to Lists, with the app Scriptable.
// Copy this from Lists > Settings, which fills in the next two lines.
const SERVER = '';
const LISTS = []; // { name: 'Links', id: 1 }, with parent: 2 to add below item 2

const KEY = 'lists-api-key';

async function call(method, path, key, body) {
  const r = new Request(SERVER + path);
  r.method = method;
  r.timeoutInterval = 20;
  r.headers = { Authorization: 'Bearer ' + key, 'Content-Type': 'application/json', Accept: 'application/json' };
  if (body) r.body = JSON.stringify(body);
  const text = await r.loadString();
  let v = {};
  try { v = JSON.parse(text); } catch {}
  const code = r.response.statusCode;
  if (code !== 200) throw new Error(v.error || 'HTTP ' + code);
  return v;
}

async function say(title, message, ...actions) {
  const a = new Alert();
  a.title = title;
  a.message = message;
  actions.forEach(x => a.addAction(x));
  a.addCancelAction(actions.length ? 'Cancel' : 'OK');
  return a.presentAlert();
}

// Started in Scriptable itself: store the API key in the iOS keychain.
async function setup() {
  const a = new Alert();
  a.title = 'Lists';
  a.message = Keychain.contains(KEY) ? 'An API key is saved. Paste another one to replace it.' : 'Paste the API key from Lists > Settings.';
  a.addSecureTextField('API key', '');
  a.addAction('Save');
  a.addCancelAction('Cancel');
  if (await a.presentAlert() === -1) return;
  const key = a.textFieldValue(0).trim();
  try {
    const me = await call('GET', '/auth/curr_user', key);
    if (me.read_only) throw new Error('This key is read-only and cannot add items.');
  } catch (e) {
    return say('Key not saved', e.message);
  }
  Keychain.set(KEY, key);
  await say('Key saved', 'Share a link to try it.');
}

function decode(s) {
  const names = { amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", nbsp: ' ' };
  return s.replace(/&(?:#(\d+)|#x([0-9a-f]+)|(\w+));/gi, (m, dec, hex, name) => {
    const n = dec ? +dec : hex ? parseInt(hex, 16) : 0;
    return n > 0 && n <= 0x10ffff ? String.fromCodePoint(n) : names[name] || m;
  });
}

// The page title, or '' if there is none within a few seconds.
async function titleOf(url) {
  if (/\.(pdf|zip|dmg|mp[34]|mov|jpe?g|png|gif|webp)([?#]|$)/i.test(url)) return '';
  try {
    const r = new Request(url);
    r.timeoutInterval = 6;
    const m = /<title[^>]*>([\s\S]*?)<\/title>/i.exec(await r.loadString());
    return m && r.response.statusCode === 200 ? decode(m[1]).replace(/\s+/g, ' ').trim() : '';
  } catch { return ''; }
}

// [ ] and ( ) would end a Markdown link early.
const link = (title, url) => {
  const u = url.replace(/\(/g, '%28').replace(/\)/g, '%29');
  const t = title.replace(/\[/g, '(').replace(/\]/g, ')').trim();
  return `[${t || u.replace(/^https?:\/\/(www\.)?/, '')}](${u})`;
};

async function share(urls, text) {
  if (!Keychain.contains(KEY)) return say('No API key yet', 'Open Scriptable and run this script once.');
  if (!LISTS.length) return say('No lists', 'Copy the script from Lists > Settings again.');
  const one = urls.length === 1;
  const a = new Alert();
  a.title = 'Add to Lists';
  a.message = urls.length ? urls.join('\n').slice(0, 300) : text.slice(0, 300);
  if (one) a.addTextField('Title', await titleOf(urls[0]));
  a.addTextField('Note, #tag, ^friday', '');
  LISTS.forEach(l => a.addAction(l.name));
  a.addCancelAction('Cancel');
  const i = await a.presentAlert();
  if (i === -1) return;
  const extra = a.textFieldValue(one ? 1 : 0).trim();
  const items = one ? [link(a.textFieldValue(0), urls[0])] : urls.length ? urls.map(u => link('', u)) : [text];
  for (const item of items) {
    const body = { task: { content: extra ? `${item} ${extra}` : item, parent_id: LISTS[i].parent || 0 } };
    if (extra) body.parse = 1; // understand #tag and ^date
    for (;;) {
      try { await call('POST', `/checklists/${LISTS[i].id}/tasks`, Keychain.get(KEY), body); break; }
      catch (e) { if (await say('Not saved', e.message, 'Try again') === -1) return; }
    }
  }
}

const text = args.plainTexts.join('\n').trim();
let urls = [...new Set(args.urls)];
if (!urls.length && /^https?:\/\/\S+$/.test(text)) urls = [text];
if (urls.length || text) await share(urls, text);
else await setup();
Script.complete();
