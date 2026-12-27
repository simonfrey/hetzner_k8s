package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/websocket"
)

// Pages that need a real browser are opened in a Chrome in the cluster
// (gitops/apps/lists/chrome.yaml), over its DevTools protocol.

// cdp is one DevTools connection. Commands are sent one after the other.
type cdp struct {
	ws      *websocket.Conn
	id      int
	session string
	loaded  bool
}

type cdpMessage struct {
	ID     int
	Method string
	Result json.RawMessage
	Error  *struct{ Message string }
}

// Chrome accepts only this origin (--remote-allow-origins), so no page that is
// open in it can reach the DevTools.
const cdpOrigin = "http://lists.internal"

func dialChrome(ctx context.Context, addr string) (*cdp, error) {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", addr)
	}
	// Chrome answers only requests for "localhost".
	hc := &http.Client{Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true}}
	r, err := http.NewRequestWithContext(ctx, "GET", "http://localhost/json/version", nil)
	if err != nil {
		return nil, err
	}
	res, err := hc.Do(r)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var v struct{ WebSocketDebuggerURL string }
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&v); err != nil {
		return nil, err
	}
	u, err := url.Parse(v.WebSocketDebuggerURL)
	if err != nil {
		return nil, err
	}
	conf, err := websocket.NewConfig("ws://localhost"+u.Path, cdpOrigin)
	if err != nil {
		return nil, err
	}
	conn, err := dial(ctx, "", "")
	if err != nil {
		return nil, err
	}
	if t, ok := ctx.Deadline(); ok {
		conn.SetDeadline(t)
	}
	ws, err := websocket.NewClient(conf, conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	ws.MaxPayloadBytes = 32 << 20
	return &cdp{ws: ws}, nil
}

func (c *cdp) send(method string, params any) error {
	c.id++
	m := map[string]any{"id": c.id, "method": method, "params": params}
	if c.session != "" {
		m["sessionId"] = c.session
	}
	return websocket.JSON.Send(c.ws, m)
}

func (c *cdp) receive() (*cdpMessage, error) {
	m := &cdpMessage{}
	if err := websocket.JSON.Receive(c.ws, m); err != nil {
		return nil, err
	}
	switch m.Method {
	case "Page.loadEventFired":
		c.loaded = true
	case "Page.javascriptDialogOpening": // would stop the page
		return m, c.send("Page.handleJavaScriptDialog", map[string]any{"accept": false})
	}
	return m, nil
}

func (c *cdp) call(method string, params map[string]any, out any) error {
	if params == nil {
		params = map[string]any{}
	}
	if err := c.send(method, params); err != nil {
		return err
	}
	id := c.id
	for {
		m, err := c.receive()
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		if m.ID != id {
			continue
		}
		if m.Error != nil {
			return fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		if out != nil {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	}
}

func (c *cdp) eval(js string, out any) error {
	var r struct {
		Result struct{ Value json.RawMessage }
	}
	if err := c.call("Runtime.evaluate", map[string]any{"expression": js, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		return err
	}
	return json.Unmarshal(r.Result.Value, out)
}

// browse opens a link in a fresh private window and returns the page as it is
// after its scripts have run, with a screenshot.
func (a *App) browse(ctx context.Context, link string) (*page, []byte, error) {
	c, err := dialChrome(ctx, a.chrome)
	if err != nil {
		return nil, nil, err
	}
	defer c.ws.Close()
	var bc struct{ BrowserContextID string }
	// disposeOnDetach closes the window also if this program dies.
	if err := c.call("Target.createBrowserContext", map[string]any{"disposeOnDetach": true}, &bc); err != nil {
		return nil, nil, err
	}
	if err := c.call("Browser.setDownloadBehavior", map[string]any{"behavior": "deny", "browserContextId": bc.BrowserContextID}, nil); err != nil {
		return nil, nil, err
	}
	var t struct{ TargetID string }
	if err := c.call("Target.createTarget", map[string]any{"url": "about:blank", "browserContextId": bc.BrowserContextID}, &t); err != nil {
		return nil, nil, err
	}
	var s struct{ SessionID string }
	if err := c.call("Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true}, &s); err != nil {
		return nil, nil, err
	}
	c.session = s.SessionID
	if err := c.call("Page.enable", nil, nil); err != nil {
		return nil, nil, err
	}
	if err := c.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 1000, "height": 750, "deviceScaleFactor": 1, "mobile": false}, nil); err != nil {
		return nil, nil, err
	}
	var nav struct{ ErrorText string }
	if err := c.call("Page.navigate", map[string]any{"url": link}, &nav); err != nil {
		return nil, nil, err
	}
	if nav.ErrorText != "" {
		return nil, nil, errors.New(nav.ErrorText)
	}
	// Wait for the page, but not for a tracker that never answers.
	var state struct {
		HTML, URL string
		Status    int
	}
	for i := 0; i < 30; i++ {
		var ready bool
		if err := c.eval(`new Promise(r => setTimeout(() => r(document.readyState === 'complete'), 500))`, &ready); err == nil && ready {
			break
		} else if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
	}
	js := `new Promise(r => setTimeout(() => r({ HTML: document.documentElement.outerHTML.slice(0, 3e6), URL: location.href,
		Status: performance.getEntriesByType('navigation')[0]?.responseStatus || 0 }), 1500))`
	if err := c.eval(js, &state); err != nil {
		return nil, nil, err
	}
	if state.Status >= 400 {
		return nil, nil, fmt.Errorf("the server answered %d", state.Status)
	}
	asked, err := url.Parse(link)
	if err != nil {
		return nil, nil, err
	}
	final, err := url.Parse(state.URL)
	if err != nil || (final.Scheme != "http" && final.Scheme != "https") {
		return nil, nil, errors.New("not a web page")
	}
	p, err := readPage(strings.NewReader(state.HTML), asked, final)
	if err != nil {
		return nil, nil, err
	}
	var shot struct{ Data string }
	if err := c.call("Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 85}, &shot); err != nil {
		return p, nil, nil // the text is still useful
	}
	b, _ := base64.StdEncoding.DecodeString(shot.Data)
	return p, b, nil
}

// proxy is the only way out for that Chrome. It uses the same rules as the
// fetcher: public addresses on ports 80 and 443, so nothing in the cluster.
func proxy(c *http.Client) http.Handler {
	tr := c.Transport.(*http.Transport)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			if r.URL.Scheme != "http" || r.URL.Host == "" {
				http.Error(w, "this is a proxy", 400)
				return
			}
			r.RequestURI = ""
			r.Header.Del("Proxy-Connection")
			r.Header.Del("Proxy-Authorization")
			res, err := tr.RoundTrip(r)
			if err != nil {
				http.Error(w, "not reachable", 502)
				return
			}
			defer res.Body.Close()
			for k, v := range res.Header {
				w.Header()[k] = v
			}
			w.WriteHeader(res.StatusCode)
			io.Copy(w, res.Body)
			return
		}
		out, err := tr.DialContext(r.Context(), "tcp", r.Host)
		if err != nil {
			http.Error(w, "not reachable", 502)
			return
		}
		defer out.Close()
		in, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			log.Printf("proxy: %v", err)
			return
		}
		defer in.Close()
		end := time.Now().Add(2 * time.Minute)
		in.SetDeadline(end)
		out.SetDeadline(end)
		if _, err := io.WriteString(in, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
			return
		}
		done := make(chan struct{}, 2)
		go func() { io.Copy(out, buf); done <- struct{}{} }()
		go func() { io.Copy(in, out); done <- struct{}{} }()
		<-done
	})
}
