package main

import (
	"context"
	"database/sql"
	"io"
	"log"
	"mime"
	"net/http"
	"path"
	"sort"
	"strings"
	"unicode"
)

func contextWith(r *http.Request, p params) context.Context {
	return context.WithValue(r.Context(), paramsKey{}, p)
}

func sortTasks(ts []*Task, less func(x, y *Task) bool) {
	sort.SliceStable(ts, func(i, j int) bool { return less(ts[i], ts[j]) })
}

var errNoStorage = httpError{503, "attachments are off: no S3 storage configured"}

// Types a browser may show directly. Everything else (HTML, SVG, ...) could run
// scripts on this origin and is only offered as a download.
var inlineTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".avif": "image/avif",
	".pdf": "application/pdf", ".txt": "text/plain; charset=utf-8", ".md": "text/plain; charset=utf-8", ".mp3": "audio/mpeg", ".mp4": "video/mp4",
}

func cleanName(s string) string {
	s = path.Base(strings.ReplaceAll(s, `\`, "/"))
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 200 {
		s = string(r[len(r)-200:])
	}
	if s == "" || s == "." || s == "/" {
		return "file"
	}
	return s
}

type counter struct {
	r io.Reader
	n int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (a *App) upload(q *req) (any, error) {
	if a.blobs == nil {
		return nil, errNoStorage
	}
	list, err := q.n("id")
	if err != nil {
		return nil, err
	}
	tid, err := q.n("tid")
	if err != nil {
		return nil, err
	}
	if _, err := a.st.task(a.st.db, list, tid); err != nil {
		return nil, err
	}
	q.r.Body = http.MaxBytesReader(q.w, q.r.Body, maxUpload+1<<20)
	mr, err := q.r.MultipartReader()
	if err != nil {
		return nil, badRequest("send the file as multipart/form-data in the field file")
	}
	for {
		part, err := mr.NextPart()
		if err != nil {
			return nil, badRequest("field file is missing")
		}
		if part.FormName() != "file" || part.FileName() == "" {
			continue
		}
		name := cleanName(part.FileName())
		ct := inlineTypes[strings.ToLower(path.Ext(name))]
		if ct == "" {
			ct = "application/octet-stream"
		}
		key := "attachments/" + randomToken()
		drop := func() {
			if err := a.blobs.Delete(context.Background(), key); err != nil {
				log.Printf("cleaning up %s: %v", key, err)
			}
		}
		c := &counter{r: io.LimitReader(part, maxUpload+1)}
		if err := a.blobs.Put(q.r.Context(), key, c, -1, ct); err != nil {
			drop()
			return nil, err
		}
		if c.n > maxUpload {
			drop()
			return nil, httpError{413, "file is larger than 100 MB"}
		}
		t, err := a.change(q, func(tx *sql.Tx, list, id int64) error {
			if err := bumpTask(tx, list, id); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO attachments(task_id,name,content_type,size,key,created_at) VALUES(?,?,?,?,?,?)`, id, name, ct, c.n, key, now())
			return err
		})
		if err != nil {
			drop()
			return nil, err
		}
		return t.Attachments[len(t.Attachments)-1], nil
	}
}

func (a *App) deleteAttachment(q *req) (any, error) {
	aid, err := q.n("aid")
	if err != nil {
		return nil, err
	}
	return a.change(q, func(tx *sql.Tx, list, id int64) error {
		if err := bumpTask(tx, list, id); err != nil {
			return err
		}
		// The object itself is removed by the next daily job.
		if _, err := tx.Exec(`INSERT OR IGNORE INTO orphans SELECT key FROM attachments WHERE id=? AND task_id=?`, aid, id); err != nil {
			return err
		}
		r, err := tx.Exec(`DELETE FROM attachments WHERE id=? AND task_id=?`, aid, id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return errNotFound
		}
		return nil
	})
}

func (a *App) download(q *req) (any, error) {
	aid, err := q.n("aid")
	if err != nil {
		return nil, err
	}
	var id, list int64
	err = a.st.db.QueryRow(`SELECT a.id,t.list_id FROM attachments a JOIN tasks t ON t.id=a.task_id JOIN lists l ON l.id=t.list_id
		WHERE a.id=? AND t.deleted_at=0 AND l.deleted_at=0`, aid).Scan(&id, &list)
	if err == sql.ErrNoRows {
		return nil, errNotFound
	} else if err != nil {
		return nil, err
	}
	if !q.id.mayUse(list) {
		return nil, errNotFound
	}
	if a.blobs == nil {
		return nil, errNoStorage
	}
	as, err := a.st.attachments(a.st.db, " WHERE id=?", aid)
	if err != nil {
		return nil, err
	}
	if len(as) == 0 {
		return nil, errNotFound
	}
	f, err := a.blobs.Get(q.r.Context(), as[0].key)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := q.w.Header()
	disp := "attachment"
	if as[0].ContentType != "application/octet-stream" {
		disp = "inline"
	}
	h.Set("Content-Type", as[0].ContentType)
	h.Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": as[0].Name}))
	h.Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(q.w, q.r, "", parseStamp(as[0].CreatedAt), f)
	return nil, nil
}
