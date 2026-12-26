package main

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

func parseStamp(s string) time.Time {
	t, _ := time.Parse("2006/01/02 15:04:05 -0700", s)
	return t
}

func stampOr(s string, def int64) int64 {
	if t := parseStamp(s); !t.IsZero() {
		return t.Unix()
	}
	return def
}

// flexInt reads a number that Checkvist sometimes sends as text ("2").
type flexInt int

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	n, err := strconv.Atoi(s)
	*f = flexInt(n)
	return err
}

type cvTask struct {
	ID        int64  `json:"id"`
	ParentID  int64  `json:"parent_id"`
	Status    int    `json:"status"`
	Position  int    `json:"position"`
	Content   string `json:"content"`
	Due       string `json:"due"`
	Priority  int    `json:"priority"`
	Tags      string `json:"tags_as_text"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	Details   struct {
		Uploads flexInt `json:"uploads_count"`
	} `json:"details"`
	Notes []struct {
		Comment   string `json:"comment"`
		CreatedAt string `json:"created_at"`
		UpdatedAt string `json:"updated_at"`
	} `json:"notes"`
}

type cvList struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Archived  bool   `json:"archived"`
	Tags      string `json:"tags_as_text"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// importCheckvist copies all lists once, read-only on the Checkvist side. List
// and item ids stay the same, so existing links and integrations keep working.
// Lists that already exist here are skipped, so it can be run again.
func importCheckvist(args []string) error {
	fl := flag.NewFlagSet("import-checkvist", flag.ExitOnError)
	base := fl.String("url", "https://checkvist.com", "Checkvist address")
	fl.Parse(args)
	in := bufio.NewReader(os.Stdin)
	ask := func(what string) string {
		fmt.Fprint(os.Stderr, what+": ")
		s, _ := in.ReadString('\n')
		return strings.TrimSpace(s)
	}
	user, key := ask("Checkvist email"), ask("Checkvist Remote API key (visible while typing)")
	client := &http.Client{Timeout: 5 * time.Minute}
	token := ""
	call := func(req *http.Request, v any) error {
		req.Header.Set("X-Client-Token", token)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			io.Copy(io.Discard, resp.Body)
			return fmt.Errorf("%s: HTTP %d", req.URL.Path, resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(v)
	}
	get := func(p string, v any) error {
		req, err := http.NewRequest("GET", *base+p, nil)
		if err != nil {
			return err
		}
		return call(req, v)
	}
	req, err := http.NewRequest("POST", *base+"/auth/login.json?version=2", strings.NewReader(url.Values{"username": {user}, "remote_key": {key}}.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var tok struct {
		Token string `json:"token"`
	}
	if err := call(req, &tok); err != nil {
		return err
	}
	token = tok.Token

	st, err := openStore(dbPath())
	if err != nil {
		return err
	}
	defer st.db.Close()
	var lists, archived []cvList
	if err := get("/checklists.json", &lists); err != nil {
		return err
	}
	if err := get("/checklists.json?archived=true", &archived); err != nil {
		return err
	}
	for i := range archived {
		archived[i].Archived = true
	}
	for _, l := range append(lists, archived...) {
		var ts []cvTask
		if err := get(fmt.Sprintf("/checklists/%d/tasks.json?with_notes=true", l.ID), &ts); err != nil {
			return err
		}
		n, err := st.importList(l, ts)
		if err != nil {
			return fmt.Errorf("list %d: %w", l.ID, err)
		}
		if !n {
			fmt.Printf("%d: already here, skipped\n", l.ID)
			continue
		}
		up := 0
		for _, t := range ts {
			up += int(t.Details.Uploads)
			if t.Details.Uploads > 0 {
				fmt.Printf("  has %d file(s), copy by hand: https://checkvist.com/checklists/%d/tasks/%d\n", t.Details.Uploads, l.ID, t.ID)
			}
		}
		fmt.Printf("%d: %d items imported, %d files to copy by hand\n", l.ID, len(ts), up)
	}
	return nil
}

// importJSON takes one list as Checkvist returns it: {"list": ..., "tasks": [...]}.
// For an import through the browser, without a Checkvist API key.
func (a *App) importJSON(q *req) (any, error) {
	var in struct {
		List  cvList   `json:"list"`
		Tasks []cvTask `json:"tasks"`
	}
	if err := json.NewDecoder(q.r.Body).Decode(&in); err != nil {
		return nil, badRequest("invalid JSON: " + err.Error())
	}
	if in.List.ID <= 0 || strings.TrimSpace(in.List.Name) == "" {
		return nil, badRequest("list id or name is missing")
	}
	done, err := a.st.importList(in.List, in.Tasks)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": in.List.ID, "imported": done, "items": len(in.Tasks)}, nil
}

func (s *Store) importList(l cvList, ts []cvTask) (bool, error) {
	done := false
	err := s.tx(func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM lists WHERE id=?`, l.ID).Scan(&n); err != nil || n > 0 {
			return err
		}
		rev, err := nextRev(tx)
		if err != nil {
			return err
		}
		t0 := now()
		if _, err := tx.Exec(`INSERT INTO lists(id,name,archived,tags,created_at,updated_at,rev) VALUES(?,?,?,?,?,?,?)`,
			l.ID, l.Name, l.Archived, joinTags(l.Tags), stampOr(l.CreatedAt, t0), stampOr(l.UpdatedAt, t0), rev); err != nil {
			return err
		}
		for _, t := range ts {
			created := stampOr(t.CreatedAt, stampOr(t.UpdatedAt, t0)) // old items have no created_at
			due := t.Due
			if d, ok := parseDue(due, time.Now().In(cfg.loc)); ok {
				due = d
			}
			if _, err := tx.Exec(`INSERT INTO tasks(id,list_id,parent_id,ord,content,status,priority,due,tags,created_at,updated_at,rev) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
				t.ID, l.ID, t.ParentID, float64(t.Position)*1024, t.Content, t.Status, t.Priority, due, joinTags(t.Tags), created, stampOr(t.UpdatedAt, created), rev); err != nil {
				return fmt.Errorf("item %d: %w", t.ID, err)
			}
			for _, n := range t.Notes {
				c := stampOr(n.CreatedAt, created)
				if _, err := tx.Exec(`INSERT INTO notes(task_id,comment,created_at,updated_at) VALUES(?,?,?,?)`, t.ID, n.Comment, c, stampOr(n.UpdatedAt, c)); err != nil {
					return err
				}
			}
		}
		done = true
		return nil
	})
	return done, err
}
