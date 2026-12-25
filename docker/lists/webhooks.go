package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"time"
)

type hook struct {
	ID      int64  `json:"id"`
	URL     string `json:"url"`
	ListID  int64  `json:"checklist_id"`
	LastRev int64  `json:"last_rev"`
	Error   string `json:"last_error"`
	secret  string
}

func (a *App) hooks() ([]*hook, error) {
	rows, err := a.st.db.Query(`SELECT id,url,list_id,secret,last_rev,last_error FROM webhooks ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*hook{}
	for rows.Next() {
		h := &hook{}
		if err := rows.Scan(&h.ID, &h.URL, &h.ListID, &h.secret, &h.LastRev, &h.Error); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (a *App) notify() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// webhookLoop delivers every change at least once: each webhook remembers the
// last rev it accepted, so nothing is lost over restarts or outages.
func (a *App) webhookLoop(ctx context.Context) {
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	next := map[int64]time.Time{}
	wait := map[int64]time.Duration{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.wake:
			time.Sleep(time.Second) // collect a burst of edits into one call
		case <-time.After(30 * time.Second):
		}
		hs, err := a.hooks()
		if err != nil {
			log.Printf("webhooks: %v", err)
			continue
		}
		for _, h := range hs {
			if time.Now().Before(next[h.ID]) {
				continue
			}
			err := a.deliver(ctx, client, h)
			if err == nil {
				delete(wait, h.ID)
				delete(next, h.ID)
				continue
			}
			wait[h.ID] = min(max(2*wait[h.ID], 30*time.Second), time.Hour)
			next[h.ID] = time.Now().Add(wait[h.ID])
			log.Printf("webhook %d failed: %v", h.ID, err)
			a.st.db.Exec(`UPDATE webhooks SET last_error=? WHERE id=?`, err.Error(), h.ID)
		}
	}
}

func (a *App) deliver(ctx context.Context, client *http.Client, h *hook) error {
	c, err := a.st.changesSince(a.st.db, h.ListID, h.LastRev)
	if err != nil {
		return err
	}
	if c.Rev == h.LastRev {
		return nil
	}
	if len(c.Tasks)+len(c.Removed) > 0 {
		body := mustJSON(map[string]any{"event": "tasks.changed", "checklist_id": h.ListID, "rev": c.Rev, "tasks": c.Tasks, "removed": c.Removed})
		req, err := http.NewRequestWithContext(ctx, "POST", h.URL, bytes.NewReader(body))
		if err != nil {
			return err
		}
		m := hmac.New(sha256.New, []byte(h.secret))
		m.Write(body)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Lists-Signature", "sha256="+hex.EncodeToString(m.Sum(nil)))
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
	}
	_, err = a.st.db.Exec(`UPDATE webhooks SET last_rev=?,last_error='' WHERE id=?`, c.Rev, h.ID)
	return err
}
