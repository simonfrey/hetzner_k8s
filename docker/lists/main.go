// Lists: a keyboard-driven outliner with a Checkvist-compatible API.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"
)

//go:embed web
var webFS embed.FS

var cfg struct {
	username, password, dataDir string
	siteKey                     string // key from Terraform for the website, reads siteList only
	siteList                    int64
	insecureCookie              bool
	loc                         *time.Location
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	cfg.username = env("LISTS_USERNAME", "simon")
	cfg.password = os.Getenv("LISTS_PASSWORD")
	cfg.dataDir = env("LISTS_DATA_DIR", "/data")
	cfg.insecureCookie = os.Getenv("LISTS_INSECURE_COOKIE") == "true"
	loc, err := time.LoadLocation(env("TZ", "Europe/Berlin"))
	if err != nil {
		log.Fatal(err)
	}
	cfg.loc = loc

	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "serve":
		err = serve()
	case "import-checkvist":
		err = importCheckvist(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q (serve, import-checkvist)", cmd)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func dbPath() string { return filepath.Join(cfg.dataDir, "lists.db") }

func serve() error {
	if len(cfg.password) < 12 {
		return errors.New("LISTS_PASSWORD must be set, at least 12 characters")
	}
	if cfg.siteKey = os.Getenv("LISTS_SITE_KEY"); cfg.siteKey != "" {
		var err error
		if cfg.siteList, err = strconv.ParseInt(os.Getenv("LISTS_SITE_LIST"), 10, 64); err != nil || cfg.siteList <= 0 || len(cfg.siteKey) < 24 {
			return errors.New("LISTS_SITE_KEY needs at least 24 characters and a list id in LISTS_SITE_LIST")
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	blobs, err := newBlobs()
	if err != nil {
		return err
	}
	if err := restoreIfEmpty(ctx, blobs, dbPath()); err != nil {
		return err
	}
	st, err := openStore(dbPath())
	if err != nil {
		return err
	}
	defer st.db.Close()
	if err := st.endOldSessions(cfg.password); err != nil {
		return err
	}
	app := newApp(st, blobs)
	go app.webhookLoop(ctx)
	go app.dailyLoop(ctx)
	for range 4 {
		go app.titleLoop(ctx)
	}

	go app.previewLoop(ctx)
	if addr := os.Getenv("LISTS_PROXY_ADDR"); addr != "" {
		p := &http.Server{Addr: addr, Handler: proxy(app.fetch), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
		go func() { log.Fatal(p.ListenAndServe()) }()
	}

	if addr := os.Getenv("LISTS_READER_ADDR"); addr != "" {
		p := &http.Server{Addr: addr, Handler: app.reader(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
		go func() { log.Fatal(p.ListenAndServe()) }()
	}

	srv := &http.Server{Addr: env("LISTS_ADDR", ":8080"), Handler: app.handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()
	log.Printf("listening on %s", srv.Addr)
	if err := srv.ListenAndServe(); !strings.Contains(err.Error(), "Server closed") {
		return err
	}
	return nil
}
