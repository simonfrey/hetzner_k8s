package main

import "database/sql"

// Deleted lists and items stay for 30 days, see purge.
type trashed struct {
	ID        int64  `json:"id"`
	ListID    int64  `json:"checklist_id"`
	List      string `json:"checklist_name"`
	Content   string `json:"content,omitempty"` // empty for a deleted list
	Items     int    `json:"item_count"`        // items that come back with it, itself not counted
	DeletedAt string `json:"deleted_at"`
}

// getTrash returns what can be restored, newest first: deleted lists, and of
// deleted items only the topmost, since the others come back with it.
func (a *App) getTrash(*req) (any, error) {
	out := struct {
		Lists []*trashed `json:"lists"`
		Tasks []*trashed `json:"tasks"`
	}{[]*trashed{}, []*trashed{}}
	read := func(to *[]*trashed, query string) error {
		rows, err := a.st.db.Query(query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			x := &trashed{}
			var at int64
			if err := rows.Scan(&x.ID, &x.ListID, &x.List, &x.Content, &at, &x.Items); err != nil {
				return err
			}
			x.DeletedAt = stamp(at)
			*to = append(*to, x)
		}
		return rows.Err()
	}
	if err := read(&out.Lists, `SELECT id,id,name,'',deleted_at,(SELECT count(*) FROM tasks t WHERE t.list_id=l.id AND t.deleted_at=0) FROM lists l WHERE deleted_at<>0 ORDER BY deleted_at DESC`); err != nil {
		return nil, err
	}
	err := read(&out.Tasks, `SELECT t.id,l.id,l.name,t.content,t.deleted_at,n.n-1 FROM tasks t
		JOIN lists l ON l.id=t.list_id AND l.deleted_at=0
		JOIN (SELECT deleted_rev,count(*) n FROM tasks WHERE deleted_at<>0 GROUP BY deleted_rev) n ON n.deleted_rev=t.deleted_rev
		LEFT JOIN tasks p ON p.id=t.parent_id
		WHERE t.deleted_at<>0 AND (p.id IS NULL OR p.deleted_rev<>t.deleted_rev) ORDER BY t.deleted_at DESC, t.deleted_rev DESC LIMIT 1000`)
	return out, err
}

func (a *App) restoreList(q *req) (any, error) {
	id, err := q.n("id")
	if err != nil {
		return nil, err
	}
	var l *List
	err = a.st.tx(func(tx *sql.Tx) error {
		rev, err := nextRev(tx)
		if err != nil {
			return err
		}
		r, err := tx.Exec(`UPDATE lists SET deleted_at=0,updated_at=?,rev=? WHERE id=? AND deleted_at<>0`, now(), rev, id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return errNotFound
		}
		// Devices have dropped these items, so they must count as changed.
		if _, err := tx.Exec(`UPDATE tasks SET rev=? WHERE list_id=? AND deleted_at=0`, rev, id); err != nil {
			return err
		}
		l, err = a.st.list(tx, id)
		return err
	})
	return l, err
}
