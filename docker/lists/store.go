package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Every change to a list or item gets the next number of one global counter
// (rev). "What changed since X" and webhooks are both built on it.
const schema = `
CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY, v TEXT NOT NULL);
INSERT OR IGNORE INTO meta VALUES('rev','1'),('custom_css','');
CREATE TABLE IF NOT EXISTS lists(
  id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL,
  archived INTEGER NOT NULL DEFAULT 0, tags TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, rev INTEGER NOT NULL, deleted_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS tasks(
  id INTEGER PRIMARY KEY AUTOINCREMENT, list_id INTEGER NOT NULL REFERENCES lists(id) ON DELETE CASCADE,
  parent_id INTEGER NOT NULL DEFAULT 0, ord REAL NOT NULL, content TEXT NOT NULL, status INTEGER NOT NULL DEFAULT 0,
  priority INTEGER NOT NULL DEFAULT 0, due TEXT NOT NULL DEFAULT '', tags TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, rev INTEGER NOT NULL,
  deleted_at INTEGER NOT NULL DEFAULT 0, deleted_rev INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS tasks_tree ON tasks(list_id, parent_id, ord);
CREATE INDEX IF NOT EXISTS tasks_rev ON tasks(rev);
CREATE TABLE IF NOT EXISTS moved(list_id INTEGER NOT NULL, task_id INTEGER NOT NULL, rev INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS notes(
  id INTEGER PRIMARY KEY AUTOINCREMENT, task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  comment TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS notes_task ON notes(task_id);
CREATE TABLE IF NOT EXISTS attachments(
  id INTEGER PRIMARY KEY AUTOINCREMENT, task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  name TEXT NOT NULL, content_type TEXT NOT NULL, size INTEGER NOT NULL, key TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS attachments_task ON attachments(task_id);
CREATE TABLE IF NOT EXISTS orphans(key TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS ops(id TEXT PRIMARY KEY, answer BLOB NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS tokens(hash TEXT PRIMARY KEY, kind TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS api_keys(
  id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, hash TEXT NOT NULL UNIQUE,
  read_only INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL,
  add_only INTEGER NOT NULL DEFAULT 0, lists TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS previews(
  url TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', site TEXT NOT NULL DEFAULT '', summary TEXT NOT NULL DEFAULT '',
  image TEXT NOT NULL DEFAULT '', rev INTEGER NOT NULL DEFAULT 0, done INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS webhooks(
  id INTEGER PRIMARY KEY AUTOINCREMENT, url TEXT NOT NULL, list_id INTEGER NOT NULL DEFAULT 0,
  secret TEXT NOT NULL, last_rev INTEGER NOT NULL, last_error TEXT NOT NULL DEFAULT '');
`

var errNotFound = errors.New("not found")

type badRequest string

func (e badRequest) Error() string { return string(e) }

type Store struct{ db *sql.DB }

func openStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	// One connection: writes are serialised, which is plenty for one user.
	// Consequence: always read rows to the end before the next query.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db}
	if err := s.tx(migrate); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// migrate updates databases and backups from before keys had a scope.
func migrate(tx *sql.Tx) error {
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM pragma_table_info('api_keys') WHERE name='lists'`).Scan(&n); err != nil || n > 0 {
		return err
	}
	// Old API tokens do not say which key they belong to: log in again.
	_, err := tx.Exec(`ALTER TABLE api_keys ADD COLUMN add_only INTEGER NOT NULL DEFAULT 0;
		ALTER TABLE api_keys ADD COLUMN lists TEXT NOT NULL DEFAULT '';
		DELETE FROM tokens WHERE kind<>'web'`)
	return err
}

func (s *Store) tx(f func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

func now() int64 { return time.Now().Unix() }

func nextRev(tx *sql.Tx) (rev int64, err error) {
	err = tx.QueryRow(`UPDATE meta SET v=CAST(v AS INTEGER)+1 WHERE k='rev' RETURNING CAST(v AS INTEGER)`).Scan(&rev)
	return
}

func currentRev(q querier) (rev int64, err error) {
	err = q.QueryRow(`SELECT CAST(v AS INTEGER) FROM meta WHERE k='rev'`).Scan(&rev)
	return
}

func touchList(tx *sql.Tx, id int64) error {
	_, err := tx.Exec(`UPDATE lists SET updated_at=? WHERE id=?`, now(), id)
	return err
}

// --- JSON shapes (field names as in the Checkvist API) ---

func stamp(t int64) string {
	if t == 0 {
		return ""
	}
	return time.Unix(t, 0).UTC().Format("2006/01/02 15:04:05 +0000")
}

func splitTags(s string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, t := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' }) {
		t = strings.TrimPrefix(strings.TrimSpace(t), "#")
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func tagHash(s string) map[string]bool {
	m := map[string]bool{}
	for _, t := range splitTags(s) {
		m[t] = false
	}
	return m
}

func joinTags(s string) string { return strings.Join(splitTags(s), ", ") }

type List struct {
	ID        int64           `json:"id"`
	Name      string          `json:"name"`
	Public    bool            `json:"public"` // always false, for Checkvist clients
	Archived  bool            `json:"archived"`
	ReadOnly  bool            `json:"read_only"`
	Role      int             `json:"role"`
	Markdown  bool            `json:"markdown?"`
	Tags      map[string]bool `json:"tags"`
	TagsText  string          `json:"tags_as_text"`
	CreatedAt string          `json:"created_at"`
	UpdatedAt string          `json:"updated_at"`
	UserCount int             `json:"user_count"`
	TaskCount int             `json:"task_count"`
	TaskDone  int             `json:"task_completed"`
	ItemCount int             `json:"item_count"`
	Percent   int             `json:"percent_completed"`
	Rev       int64           `json:"rev"`
}

func (s *Store) lists(q querier, where string, args ...any) ([]*List, error) {
	rows, err := q.Query(`SELECT id,name,archived,tags,created_at,updated_at,rev FROM lists WHERE deleted_at=0 AND `+where, args...)
	if err != nil {
		return nil, err
	}
	out := []*List{}
	by := map[int64]*List{}
	for rows.Next() {
		l := &List{Role: 1, Markdown: true, UserCount: 1}
		var c, u int64
		if err := rows.Scan(&l.ID, &l.Name, &l.Archived, &l.TagsText, &c, &u, &l.Rev); err != nil {
			rows.Close()
			return nil, err
		}
		l.CreatedAt, l.UpdatedAt, l.Tags = stamp(c), stamp(u), tagHash(l.TagsText)
		out = append(out, l)
		by[l.ID] = l
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// task_count/task_completed count leaves only, item_count counts everything.
	rows, err = q.Query(`SELECT t.list_id, COUNT(*), SUM(p.parent_id IS NULL), SUM(p.parent_id IS NULL AND t.status<>0)
		FROM tasks t LEFT JOIN (SELECT DISTINCT list_id, parent_id FROM tasks WHERE deleted_at=0) p ON p.parent_id=t.id AND p.list_id=t.list_id
		WHERE t.deleted_at=0 GROUP BY t.list_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var items, leaves, done int
		if err := rows.Scan(&id, &items, &leaves, &done); err != nil {
			return nil, err
		}
		if l := by[id]; l != nil {
			l.ItemCount, l.TaskCount, l.TaskDone = items, leaves, done
			if leaves > 0 {
				l.Percent = done * 100 / leaves
			}
		}
	}
	return out, rows.Err()
}

func (s *Store) list(q querier, id int64) (*List, error) {
	ls, err := s.lists(q, "id=?", id)
	if err != nil {
		return nil, err
	}
	if len(ls) == 0 {
		return nil, errNotFound
	}
	return ls[0], nil
}

type Note struct {
	ID        int64  `json:"id"`
	TaskID    int64  `json:"task_id"`
	Comment   string `json:"comment"`
	UserID    int    `json:"user_id"`
	Username  string `json:"username"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type Attachment struct {
	ID          int64  `json:"id"`
	TaskID      int64  `json:"task_id"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	URL         string `json:"url"`
	CreatedAt   string `json:"created_at"`
	key         string
	listID      int64
}

type Task struct {
	ID          int64           `json:"id"`
	ParentID    int64           `json:"parent_id"`
	ListID      int64           `json:"checklist_id"`
	Status      int             `json:"status"`
	Position    int             `json:"position"`
	Children    []int64         `json:"tasks"`
	UpdateLine  string          `json:"update_line"`
	UpdatedAt   string          `json:"updated_at"`
	CreatedAt   string          `json:"created_at"`
	Due         *string         `json:"due"`
	Content     string          `json:"content"`
	Comments    int             `json:"comments_count"`
	Assignees   []int64         `json:"assignee_ids"`
	Details     map[string]any  `json:"details"`
	Priority    prio            `json:"priority"`
	LinkIDs     []int64         `json:"link_ids"`
	BacklinkIDs []int64         `json:"backlink_ids"`
	Tags        map[string]bool `json:"tags"`
	TagsText    string          `json:"tags_as_text"`
	Notes       *[]*Note        `json:"notes,omitempty"`
	Attachments []*Attachment   `json:"attachments"`
	Ord         float64         `json:"ord"`
	Rev         int64           `json:"rev"`
	Deleted     bool            `json:"deleted,omitempty"`
	updated     int64
}

// prio is null in JSON when there is no priority, as in Checkvist.
type prio int

func (p prio) MarshalJSON() ([]byte, error) {
	if p == 0 {
		return []byte("null"), nil
	}
	return []byte(strconv.Itoa(int(p))), nil
}

// Links to other items are written as [text](/item/ID).
var reItemLink = regexp.MustCompile(`\]\(/item/(\d+)\)`)

func (t *Task) addLinks(text string) {
	for _, m := range reItemLink.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && !slices.Contains(t.LinkIDs, n) {
			t.LinkIDs = append(t.LinkIDs, n)
		}
	}
}

const taskCols = `t.id,t.parent_id,t.list_id,t.status,t.ord,t.updated_at,t.created_at,t.due,t.content,t.priority,t.tags,t.rev,t.deleted_at<>0`

// tasks loads the matching items with position, child ids, notes and attachments.
func (s *Store) tasks(q querier, withNotes bool, where string, args ...any) ([]*Task, error) {
	rows, err := q.Query(`SELECT `+taskCols+` FROM tasks t WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	out := []*Task{}
	by := map[int64]*Task{}
	listIDs := map[int64]bool{}
	for rows.Next() {
		t := &Task{Children: []int64{}, Assignees: []int64{}, Details: map[string]any{}, LinkIDs: []int64{}, BacklinkIDs: []int64{}, Attachments: []*Attachment{}}
		var due string
		var created int64
		if err := rows.Scan(&t.ID, &t.ParentID, &t.ListID, &t.Status, &t.Ord, &t.updated, &created, &due, &t.Content, &t.Priority, &t.TagsText, &t.Rev, &t.Deleted); err != nil {
			rows.Close()
			return nil, err
		}
		if due != "" {
			t.Due = &due
		}
		t.UpdatedAt, t.CreatedAt, t.Tags = stamp(t.updated), stamp(created), tagHash(t.TagsText)
		if withNotes {
			t.Notes = &[]*Note{}
		}
		t.addLinks(t.Content)
		out = append(out, t)
		by[t.ID] = t
		listIDs[t.ListID] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	for listID := range listIDs {
		rows, err = q.Query(`SELECT id,parent_id FROM tasks WHERE list_id=? AND deleted_at=0 ORDER BY parent_id,ord,id`, listID)
		if err != nil {
			return nil, err
		}
		pos, last := 0, int64(-1)
		for rows.Next() {
			var id, parent int64
			if err := rows.Scan(&id, &parent); err != nil {
				rows.Close()
				return nil, err
			}
			if parent != last {
				pos, last = 0, parent
			}
			pos++
			if t := by[id]; t != nil {
				t.Position = pos
			}
			if p := by[parent]; p != nil {
				p.Children = append(p.Children, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	filter, fargs := "", []any{}
	if len(out) == 1 {
		filter, fargs = " WHERE task_id=?", []any{out[0].ID}
	}
	rows, err = q.Query(`SELECT id,task_id,comment,created_at,updated_at FROM notes`+filter+` ORDER BY id`, fargs...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		n := &Note{UserID: 1, Username: cfg.username}
		var c, u int64
		if err := rows.Scan(&n.ID, &n.TaskID, &n.Comment, &c, &u); err != nil {
			rows.Close()
			return nil, err
		}
		n.CreatedAt, n.UpdatedAt = stamp(c), stamp(u)
		if t := by[n.TaskID]; t != nil {
			t.Comments++
			t.addLinks(n.Comment)
			if withNotes {
				*t.Notes = append(*t.Notes, n)
			}
		}
	}
	rows.Close()
	atts, err := s.attachments(q, filter, fargs...)
	if err != nil {
		return nil, err
	}
	for _, a := range atts {
		if t := by[a.TaskID]; t != nil {
			t.Attachments = append(t.Attachments, a)
			t.Details["uploads_count"] = len(t.Attachments)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.ParentID != b.ParentID {
			return a.ParentID < b.ParentID
		}
		return a.Position < b.Position
	})
	return out, nil
}

func (s *Store) attachments(q querier, where string, args ...any) ([]*Attachment, error) {
	rows, err := q.Query(`SELECT id,task_id,name,content_type,size,key,created_at FROM attachments`+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Attachment{}
	for rows.Next() {
		a := &Attachment{}
		var c int64
		if err := rows.Scan(&a.ID, &a.TaskID, &a.Name, &a.ContentType, &a.Size, &a.key, &c); err != nil {
			return nil, err
		}
		a.CreatedAt, a.URL = stamp(c), fmt.Sprintf("/attachments/%d", a.ID)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) task(q querier, listID, id int64) (*Task, error) {
	ts, err := s.tasks(q, true, "t.list_id=? AND t.id=? AND t.deleted_at=0", listID, id)
	if err != nil {
		return nil, err
	}
	if len(ts) == 0 {
		return nil, errNotFound
	}
	return ts[0], nil
}

// --- tree operations ---

// Where to put an item below its parent: after a sibling, at a 1-based
// position, or (zero value) at the end.
type place struct {
	after *int64 // sibling id; 0 = first
	pos   int
}

type sib struct {
	id  int64
	ord float64
}

func siblings(tx *sql.Tx, listID, parent, except int64) ([]sib, error) {
	rows, err := tx.Query(`SELECT id,ord FROM tasks WHERE list_id=? AND parent_id=? AND id<>? AND deleted_at=0 ORDER BY ord,id`, listID, parent, except)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []sib
	for rows.Next() {
		var x sib
		if err := rows.Scan(&x.id, &x.ord); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// ordFor returns n sort keys for a gap between siblings. Only when the gap has
// become too small are the siblings renumbered.
func ordFor(tx *sql.Tx, listID, parent, except int64, p place, n int, rev int64) (float64, float64, error) {
	sibs, err := siblings(tx, listID, parent, except)
	if err != nil {
		return 0, 0, err
	}
	i := len(sibs)
	if p.after != nil {
		i = 0
		if *p.after != 0 {
			i = -1
			for k, x := range sibs {
				if x.id == *p.after {
					i = k + 1
				}
			}
			if i < 0 {
				i = len(sibs)
			}
		}
	} else if p.pos > 0 && p.pos-1 < i {
		i = p.pos - 1
	}
	if i == len(sibs) {
		base := 0.0
		if i > 0 {
			base = sibs[i-1].ord
		}
		return base + 1024, 1024, nil
	}
	if i == 0 {
		return sibs[0].ord - 1024*float64(n), 1024, nil
	}
	step := (sibs[i].ord - sibs[i-1].ord) / float64(n+1)
	if step > 1e-6 {
		return sibs[i-1].ord + step, step, nil
	}
	for k, x := range sibs {
		if _, err := tx.Exec(`UPDATE tasks SET ord=?,rev=? WHERE id=?`, float64(k+1)*1024, rev, x.id); err != nil {
			return 0, 0, err
		}
	}
	step = 1024 / float64(n+1)
	return float64(i)*1024 + step, step, nil
}

type taskFields struct {
	content, due, tags       *string
	parent, priority, status *int64
	place                    place
	placed                   bool
}

func checkParent(tx *sql.Tx, listID, id, parent int64) error {
	seen := 0
	for p := parent; p != 0; {
		if p == id {
			return badRequest("an item cannot be moved below itself")
		}
		if seen++; seen > 1000 {
			return badRequest("tree too deep")
		}
		err := tx.QueryRow(`SELECT parent_id FROM tasks WHERE id=? AND list_id=? AND deleted_at=0`, p, listID).Scan(&p)
		if err == sql.ErrNoRows {
			return badRequest("parent item not found")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *Store) createTask(tx *sql.Tx, listID int64, f taskFields) (int64, error) {
	rev, err := nextRev(tx)
	if err != nil {
		return 0, err
	}
	var parent, prio, status int64
	if f.parent != nil {
		parent = *f.parent
	}
	if err := checkParent(tx, listID, -1, parent); err != nil {
		return 0, err
	}
	if f.priority != nil {
		prio = *f.priority
	}
	if f.status != nil {
		status = *f.status
	}
	if prio < 0 || prio > 9 || status < 0 || status > 2 {
		return 0, badRequest("priority must be 0..9 and status 0..2")
	}
	ord, _, err := ordFor(tx, listID, parent, 0, f.place, 1, rev)
	if err != nil {
		return 0, err
	}
	t := now()
	r, err := tx.Exec(`INSERT INTO tasks(list_id,parent_id,ord,content,status,priority,due,tags,created_at,updated_at,rev) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		listID, parent, ord, deref(f.content), status, prio, deref(f.due), joinTags(deref(f.tags)), t, t, rev)
	if err != nil {
		return 0, err
	}
	id, err := r.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := rollUp(tx, parent, rev); err != nil {
		return 0, err
	}
	return id, touchList(tx, listID)
}

func (s *Store) updateTask(tx *sql.Tx, listID, id int64, f taskFields) error {
	var oldParent int64
	err := tx.QueryRow(`SELECT parent_id FROM tasks WHERE id=? AND list_id=? AND deleted_at=0`, id, listID).Scan(&oldParent)
	if err == sql.ErrNoRows {
		return errNotFound
	} else if err != nil {
		return err
	}
	rev, err := nextRev(tx)
	if err != nil {
		return err
	}
	set, args := []string{"rev=?", "updated_at=?"}, []any{rev, now()}
	add := func(col string, v any) { set = append(set, col+"=?"); args = append(args, v) }
	if f.content != nil {
		add("content", *f.content)
	}
	if f.due != nil {
		add("due", *f.due)
	}
	if f.tags != nil {
		add("tags", joinTags(*f.tags))
	}
	if f.priority != nil {
		if *f.priority < 0 || *f.priority > 9 {
			return badRequest("priority must be 0..9")
		}
		add("priority", *f.priority)
	}
	parent := oldParent
	if f.parent != nil {
		parent = *f.parent
	}
	if parent != oldParent || f.placed {
		if err := checkParent(tx, listID, id, parent); err != nil {
			return err
		}
		ord, _, err := ordFor(tx, listID, parent, id, f.place, 1, rev)
		if err != nil {
			return err
		}
		add("parent_id", parent)
		add("ord", ord)
	}
	if _, err := tx.Exec(`UPDATE tasks SET `+strings.Join(set, ",")+` WHERE id=?`, append(args, id)...); err != nil {
		return err
	}
	if parent != oldParent {
		if err := rollUp(tx, oldParent, rev); err != nil {
			return err
		}
		if err := rollUp(tx, parent, rev); err != nil {
			return err
		}
	}
	return touchList(tx, listID)
}

const subtreeSQL = `WITH RECURSIVE sub(id) AS (SELECT id FROM tasks WHERE id=? UNION SELECT t.id FROM tasks t JOIN sub ON t.parent_id=sub.id) `

// rollUp keeps a parent's status the sum of its children: open as long as one
// child is open. It stops at the first ancestor that does not change.
func rollUp(tx *sql.Tx, id, rev int64) error {
	for id != 0 {
		var kids, open, closed int
		if err := tx.QueryRow(`SELECT COUNT(*),COALESCE(SUM(status=0),0),COALESCE(SUM(status=1),0) FROM tasks WHERE parent_id=? AND deleted_at=0`, id).Scan(&kids, &open, &closed); err != nil {
			return err
		}
		if kids == 0 {
			return nil
		}
		want := 2
		if open > 0 {
			want = 0
		} else if closed > 0 {
			want = 1
		}
		var have int
		var parent int64
		if err := tx.QueryRow(`SELECT status,parent_id FROM tasks WHERE id=?`, id).Scan(&have, &parent); err != nil {
			return err
		}
		if have == want {
			return nil
		}
		if _, err := tx.Exec(`UPDATE tasks SET status=?,rev=?,updated_at=? WHERE id=?`, want, rev, now(), id); err != nil {
			return err
		}
		id = parent
	}
	return nil
}

func (s *Store) setStatus(tx *sql.Tx, listID, id int64, status int) error {
	var parent int64
	err := tx.QueryRow(`SELECT parent_id FROM tasks WHERE id=? AND list_id=? AND deleted_at=0`, id, listID).Scan(&parent)
	if err == sql.ErrNoRows {
		return errNotFound
	} else if err != nil {
		return err
	}
	rev, err := nextRev(tx)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(subtreeSQL+`UPDATE tasks SET status=?,rev=?,updated_at=? WHERE id IN (SELECT id FROM sub) AND deleted_at=0 AND status<>?`, id, status, rev, now(), status); err != nil {
		return err
	}
	if err := rollUp(tx, parent, rev); err != nil {
		return err
	}
	return touchList(tx, listID)
}

func (s *Store) deleteTask(tx *sql.Tx, listID, id int64) error {
	var parent int64
	err := tx.QueryRow(`SELECT parent_id FROM tasks WHERE id=? AND list_id=? AND deleted_at=0`, id, listID).Scan(&parent)
	if err == sql.ErrNoRows {
		return errNotFound
	} else if err != nil {
		return err
	}
	rev, err := nextRev(tx)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(subtreeSQL+`UPDATE tasks SET deleted_at=?,deleted_rev=?,rev=? WHERE id IN (SELECT id FROM sub) AND deleted_at=0`, id, now(), rev, rev); err != nil {
		return err
	}
	if err := rollUp(tx, parent, rev); err != nil {
		return err
	}
	return touchList(tx, listID)
}

// restoreTask undoes deleteTask: exactly the items that went with this delete.
func (s *Store) restoreTask(tx *sql.Tx, listID, id int64) error {
	var parent, drev int64
	err := tx.QueryRow(`SELECT parent_id,deleted_rev FROM tasks WHERE id=? AND list_id=? AND deleted_at<>0`, id, listID).Scan(&parent, &drev)
	if err == sql.ErrNoRows {
		return errNotFound
	} else if err != nil {
		return err
	}
	rev, err := nextRev(tx)
	if err != nil {
		return err
	}
	if parent != 0 {
		var there int
		if err := tx.QueryRow(`SELECT count(*) FROM tasks WHERE id=? AND list_id=? AND deleted_at=0`, parent, listID).Scan(&there); err != nil {
			return err
		}
		if there == 0 { // its parent is gone: to the top of the list
			parent = 0
			ord, _, err := ordFor(tx, listID, 0, id, place{pos: 1}, 1, rev)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE tasks SET parent_id=0,ord=? WHERE id=?`, ord, id); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(subtreeSQL+`UPDATE tasks SET deleted_at=0,deleted_rev=0,rev=? WHERE id IN (SELECT id FROM sub) AND deleted_rev=?`, id, rev, drev); err != nil {
		return err
	}
	if err := rollUp(tx, parent, rev); err != nil {
		return err
	}
	return touchList(tx, listID)
}

// moveToList moves an item with its subtree to another list, as the first item
// there or (below not 0) below one of its items.
func (s *Store) moveToList(tx *sql.Tx, listID, id, target, below int64) error {
	var parent int64
	err := tx.QueryRow(`SELECT parent_id FROM tasks WHERE id=? AND list_id=? AND deleted_at=0`, id, listID).Scan(&parent)
	if err == sql.ErrNoRows {
		return errNotFound
	} else if err != nil {
		return err
	}
	if _, err := s.list(tx, target); err != nil {
		return err
	}
	if err := checkParent(tx, target, id, below); err != nil {
		return err
	}
	rev, err := nextRev(tx)
	if err != nil {
		return err
	}
	ord, _, err := ordFor(tx, target, below, id, place{pos: 1}, 1, rev)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(subtreeSQL+`INSERT INTO moved SELECT ?,s.id,? FROM sub s JOIN tasks t ON t.id=s.id AND t.deleted_at=0`, id, listID, rev); err != nil {
		return err
	}
	if _, err := tx.Exec(subtreeSQL+`UPDATE tasks SET list_id=?,rev=? WHERE id IN (SELECT id FROM sub)`, id, target, rev); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE tasks SET parent_id=?,ord=? WHERE id=?`, below, ord, id); err != nil {
		return err
	}
	if err := rollUp(tx, parent, rev); err != nil {
		return err
	}
	if err := rollUp(tx, below, rev); err != nil {
		return err
	}
	if err := touchList(tx, listID); err != nil {
		return err
	}
	return touchList(tx, target)
}

// bumpTask marks an item as changed after a note or attachment change.
func bumpTask(tx *sql.Tx, listID, id int64) error {
	rev, err := nextRev(tx)
	if err != nil {
		return err
	}
	r, err := tx.Exec(`UPDATE tasks SET rev=? WHERE id=? AND list_id=? AND deleted_at=0`, rev, id, listID)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

type changes struct {
	Rev     int64   `json:"rev"`
	Tasks   []*Task `json:"tasks"`
	Removed []int64 `json:"removed"`
}

// changesSince returns changed items plus the ids that are gone (deleted or
// moved to another list). listID 0 means all lists.
func (s *Store) changesSince(q querier, listID, since int64) (*changes, error) {
	c := &changes{Tasks: []*Task{}, Removed: []int64{}}
	var err error
	if c.Rev, err = currentRev(q); err != nil || c.Rev <= since {
		return c, err
	}
	ts, err := s.tasks(q, true, `t.rev>? AND (?=0 OR t.list_id=?) AND t.list_id IN (SELECT id FROM lists WHERE deleted_at=0)`, since, listID, listID)
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		if t.Deleted {
			c.Removed = append(c.Removed, t.ID)
		} else {
			c.Tasks = append(c.Tasks, t)
		}
	}
	if listID != 0 {
		rows, err := q.Query(`SELECT DISTINCT m.task_id FROM moved m JOIN tasks t ON t.id=m.task_id WHERE m.list_id=? AND m.rev>? AND t.list_id<>m.list_id`, listID, since)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			c.Removed = append(c.Removed, id)
		}
	}
	return c, nil
}

// purge removes what was deleted more than 30 days ago and returns the object
// keys of the attachments that went with it.
func (s *Store) purge() ([]string, error) {
	var keys []string
	err := s.tx(func(tx *sql.Tx) error {
		old := now() - 30*86400
		cond := `(SELECT id FROM tasks WHERE (deleted_at<>0 AND deleted_at<?) OR list_id IN (SELECT id FROM lists WHERE deleted_at<>0 AND deleted_at<?))`
		for _, q := range []string{
			`INSERT OR IGNORE INTO orphans SELECT key FROM attachments WHERE task_id IN ` + cond,
			`DELETE FROM tasks WHERE id IN ` + cond,
		} {
			if _, err := tx.Exec(q, old, old); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM lists WHERE deleted_at<>0 AND deleted_at<?`, old); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM tokens WHERE created_at<CASE kind WHEN 'web' THEN ? ELSE ? END`, now()-webSession, now()-90*86400); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM ops WHERE created_at<?`, old); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT key FROM orphans`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			keys = append(keys, k)
		}
		return rows.Err()
	})
	return keys, err
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
