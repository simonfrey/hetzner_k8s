# Lists

Keyboard-driven outliner at https://list.tools.simon-frey.com, a self-hosted replacement for Checkvist. One Go binary with SQLite; the page is built in and loads nothing from other hosts.

- Log in as `simon` with `terraform output -raw lists_password`.
- `?` shows all shortcuts, `Shift Shift` all commands.
- API keys, webhooks and custom CSS are under Settings.

## First setup

1. `terraform apply` creates the namespace, password and S3 key. Do this before ArgoCD syncs the new manifests.
2. Push. CI builds the image. A new GHCR package is private at first: make it public once, like the others.
3. Copy the lists from Checkvist (reads only; ids stay the same; lists that already exist are skipped):

       kubectl -n lists exec -it deploy/lists -- /lists import-checkvist

   It asks for the Checkvist email and Remote API key. The API has no file download, so it prints a link to every item with files.

`POST /import_checkvist` does the same for one list, `{"list": ..., "tasks": [...]}` as returned by Checkvist, from a logged-in browser only.

## API

Same paths and JSON as the [Checkvist API](https://checkvist.com/auth/api): login and refresh, checklists, tasks, import, tags, close/invalidate/reopen, comments. Send an API key as `Authorization: Bearer <key>`, or use the Checkvist login with the key as `remote_key`. Bodies can be form data or JSON.

Not there: XML, `repeat`, assignees, `replace_existing` and OPML in imports, list roles, public lists. Nothing can be read without a login; `checklist[public]=1` is refused.

Keys are created under Settings, each with an access type and either all or only certain lists:

| Access | May do |
|---|---|
| Full access | Everything except settings and keys |
| Read-only | Read |
| Add only | `POST /checklists/ID/tasks` and `POST /checklists/ID/import`. Reads, changes and deletes nothing; the answer has only the id and text of the new item |

A key for certain lists gets 403 for all others, cannot create lists or webhooks, and `/checklists`, `/search` and `/due_tasks` show it only its own. `GET /auth/curr_user` tells what a key may do. Deleting a key also ends its logins.

`LISTS_SITE_KEY` (from Terraform) is the key of simon-frey.com/links. It can only read the items of the list in `LISTS_SITE_LIST`.

Additional:

| Call | What it does |
|---|---|
| `GET /checklists/ID/changes?since=REV` | Changed items and `removed` ids since `REV` (start with 0), plus the new `rev` |
| `GET /changes?since=REV` | The same over all lists |
| `GET /search?q=words` | Open items in all lists, `&closed=1` for all |
| `GET /due_tasks` | Open items with a due date |
| `POST /checklists/ID/tasks/TID/attachments` | Upload, multipart field `file`, up to 100 MB |
| `DELETE /checklists/ID/tasks/TID/attachments/AID` | Remove a file |
| `GET /attachments/AID` | Download |
| `GET /trash` | Lists and items deleted in the last 30 days |
| `POST /checklists/ID/tasks/TID/restore` | Undo a delete. Goes to the top level if the parent is gone |
| `POST /checklists/ID/restore` | Bring back a deleted list |
| `POST /checklists/ID/tasks/TID/move` | To another list, `to_checklist_id`, optional `parent_id` (an item there) |
| `POST /checklists/ID/titles` | Look up titles of bare links, optional `task_ids` (with their sub-items) |
| `GET /previews?since=REV` | Link previews: `url`, `title`, `site`, `summary`, `image`. Not for keys limited to lists |
| `GET /previews/IMAGE` | The picture of a preview, a small JPEG |
| `POST /checklists/ID/previews` | Look up previews that are missing or incomplete, optional `task_ids` (with their sub-items) |
| `GET, POST /webhooks`, `DELETE /webhooks/HID` | `url`, optional `checklist_id` |

Creating and changing items also accepts `after_id` (0 = first) instead of `task[position]`.

Webhooks get a POST with `event`, `rev`, `tasks` and `removed`. `X-Lists-Signature` is `sha256=` plus the HMAC-SHA256 of the body with the secret shown at creation. Delivery is at least once and repeated until it succeeds.

## Links

- **Titles:** a new item that is only an address becomes `[title](address)` a moment later, however it was added. For existing ones there are the commands `ft` and "Fetch titles of all bare links in this list". The server opens the page for this (`titles.go`), only on ports 80 and 443 of public addresses, so never anything in the cluster. Pages that want a login or block programs keep the plain address.
- **Previews:** the first link of an item gets a card with picture, summary and site name; the item itself is not changed. New links get it by themselves, existing ones with `fp` or "Fetch previews of all links in this list". `pv` hides the cards. See below.
- **Between items:** `[[` while editing finds an item in any list and inserts `[text](/item/ID)`. The other item shows "Linked from". In the API: `link_ids` on all items, `backlink_ids` when reading a single one.

## Link previews

`previews.go` looks up one link at a time; the table `previews` is also the queue, so a restart loses nothing.

1. The server reads the page like it does for titles: `og:image` and the text of the article.
2. If the picture or the text is missing, Chrome (`gitops/apps/lists/chrome.yaml`) opens the page and takes a screenshot. It uses a fresh private window each time and does not hide that it is automated, so pages with a bot check get no card.
3. The page title and up to 10,000 characters of text go to [noirdoc](https://noirdoc.de/docs/) for a summary (`summary.go`); the address does not. With very little text the page's own description is used instead.
4. Pictures become JPEGs of at most 480 px in the bucket, under `previews/`.

Only models hosted in Germany are used: Mistral Small on IONOS, then Gemma on AKI.IO. Every answer names its provider; if it is not in `NOIRDOC_PROVIDERS`, the answer is dropped and summaries stay off until the next start. Also set the data residency of the key to DE in the noirdoc portal. `NOIRDOC_PER_DAY` (500) limits the cost. The key is `lists_noirdoc_api_key` in Terraform; without it there are cards but no summaries.

Chrome has no access to the network except through a proxy in this app (`LISTS_PROXY_ADDR`), which allows only public addresses on ports 80 and 443. The image is pinned; update it from time to time.

## Page reader for other apps

`reader.go` gives the text of web pages to other apps in the cluster, so that this Chrome is the only one they need. Open WebUI uses it as its "external web loader": `POST /read` with `{"urls": [...]}`. The server reads the page itself; Chrome is used only if there is hardly any text without scripts, for one page at a time. The same limits apply: public addresses on ports 80 and 443.

It has its own port (`LISTS_READER_ADDR`) without a login. The network policy in `gitops/apps/lists/chrome.yaml` lets only Open WebUI in. It reads nothing from the lists.

## Staying signed in

A browser stays signed in until it has not been used for 400 days (the most that browsers allow). A new `LISTS_PASSWORD` signs out all browsers at the next start; API keys stay valid.

## Offline and as an app

The page works without a connection and can be installed: in iOS Safari Share > Add to Home Screen, in Chrome the install button in the address bar. On touch screens there is a bar with the most used actions; tapping the selected item edits it.

- `web/sw.js` keeps the page itself, `web/store.js` keeps all lists in IndexedDB. The page always shows this copy plus the changes that are not sent yet.
- Changes are stored on the device first and sent in order. Each has an `X-Op-Id`, so one that is sent twice counts once (kept 30 days in the table `ops`; only for browser sessions).
- If two devices change the same field, the last one to be sent wins. A new item whose parent is gone goes to the end of the list. Texts the server refuses are shown and can be copied.
- With a connection only: creating, renaming, archiving and deleting lists, restoring, fetching titles, Settings, opening attached files. Pasted outlines and new files are stored and appear once sent.
- Logging out removes everything from the device.

## Sharing from iOS

With the app [Scriptable](https://scriptable.app/):

1. In Settings, create a key: "Add only", and only the lists to share to.
2. Press "Copy iOS script" next to it and paste it into a new script in Scriptable.
3. In the settings of that script, turn on URLs and Text as share sheet inputs.
4. Run it once in Scriptable and paste the key. It is kept in the iOS keychain, not in the script.

Then: Share > Run Script > the script. It suggests the page title and asks for the list. To add below a certain item, add `parent: <item id>` to the list in the second line of the script. Source: `web/ios-share.js`.

## Custom CSS

The body has the id `list_<id>` (or `due`). Items are `.task` with `.closed`, `.invalid`, `.selected`, `.dueOverdue`, `.dueToday`, `.dueAsap`, `.dueFuture`. Example, hiding future items in one list: `#list_123 .dueFuture { display: none }`.

## Files and backups

Both are in the private bucket `lists` of the simon-frey.com MinIO, reachable only through the app. The database is backed up daily, the last 30 are kept, and the newest is restored when the volume is empty. MinIO runs in the same cluster: this covers a lost app volume, not the loss of both volumes.

## Development

    go test ./...
    CHROME_TEST_ADDR=127.0.0.1:9333 go test -run Chrome ./...   # with google-chrome --headless=new --remote-debugging-port=9333 --remote-allow-origins=http://lists.internal
    LISTS_ADDR=127.0.0.1:8099 LISTS_PASSWORD=local-test-only LISTS_DATA_DIR=/tmp/lists LISTS_BLOB_DIR=/tmp/lists-files LISTS_INSECURE_COOKIE=true go run .

(`/tmp/lists` must exist.)
