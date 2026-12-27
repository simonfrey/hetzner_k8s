package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Attachments and database backups live in one private S3 bucket.
type Blobs interface {
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	Get(ctx context.Context, key string) (io.ReadSeekCloser, error)
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string) ([]string, error)
}

type s3Blobs struct {
	c      *minio.Client
	bucket string
}

// newBlobs returns nil if no storage is configured: attachments and backups are off then.
func newBlobs() (Blobs, error) {
	if dir := os.Getenv("LISTS_BLOB_DIR"); dir != "" {
		return dirBlobs(dir), os.MkdirAll(dir, 0o700)
	}
	ep := os.Getenv("S3_ENDPOINT")
	if ep == "" {
		log.Print("S3_ENDPOINT is empty: no attachments and no backups")
		return nil, nil
	}
	secure := strings.HasPrefix(ep, "https://")
	ep = strings.TrimPrefix(strings.TrimPrefix(ep, "https://"), "http://")
	c, err := minio.New(ep, &minio.Options{
		Creds:  credentials.NewStaticV4(os.Getenv("S3_ACCESS_KEY"), os.Getenv("S3_SECRET_KEY"), ""),
		Secure: secure, Region: env("S3_REGION", "us-east-1"),
	})
	return &s3Blobs{c, env("S3_BUCKET", "lists")}, err
}

func (b *s3Blobs) Put(ctx context.Context, key string, r io.Reader, size int64, ct string) error {
	_, err := b.c.PutObject(ctx, b.bucket, key, r, size, minio.PutObjectOptions{ContentType: ct, PartSize: 8 << 20})
	return err
}

func (b *s3Blobs) Get(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	o, err := b.c.GetObject(ctx, b.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	if _, err := o.Stat(); err != nil {
		o.Close()
		return nil, err
	}
	return o, nil
}

func (b *s3Blobs) Delete(ctx context.Context, key string) error {
	return b.c.RemoveObject(ctx, b.bucket, key, minio.RemoveObjectOptions{})
}

func (b *s3Blobs) List(ctx context.Context, prefix string) ([]string, error) {
	var out []string
	for o := range b.c.ListObjects(ctx, b.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, o.Err
		}
		out = append(out, o.Key)
	}
	sort.Strings(out)
	return out, nil
}

// dirBlobs keeps files in a local directory. For development and tests.
type dirBlobs string

func (d dirBlobs) path(key string) string {
	return filepath.Join(string(d), strings.ReplaceAll(key, "/", "__"))
}
func (d dirBlobs) Put(_ context.Context, key string, r io.Reader, _ int64, _ string) error {
	f, err := os.Create(d.path(key))
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
func (d dirBlobs) Get(_ context.Context, key string) (io.ReadSeekCloser, error) {
	return os.Open(d.path(key))
}
func (d dirBlobs) Delete(_ context.Context, key string) error {
	err := os.Remove(d.path(key))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
func (d dirBlobs) List(_ context.Context, prefix string) ([]string, error) {
	es, err := os.ReadDir(string(d))
	var out []string
	for _, e := range es {
		if k := strings.ReplaceAll(e.Name(), "__", "/"); strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out, err
}

const (
	backupPrefix = "backup/"
	keepBackups  = 30
)

func backup(ctx context.Context, db *sql.DB, b Blobs) error {
	tmp := filepath.Join(cfg.dataDir, "backup.tmp")
	os.Remove(tmp)
	defer os.Remove(tmp)
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		return err
	}
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	key := backupPrefix + time.Now().UTC().Format("20060102T150405Z") + ".db"
	if err := b.Put(ctx, key, f, fi.Size(), "application/vnd.sqlite3"); err != nil {
		return err
	}
	log.Printf("backup %s written (%d bytes)", key, fi.Size())
	keys, err := b.List(ctx, backupPrefix)
	if err != nil {
		return err
	}
	for ; len(keys) > keepBackups; keys = keys[1:] {
		if err := b.Delete(ctx, keys[0]); err != nil {
			return err
		}
	}
	return nil
}

// restoreIfEmpty fetches the newest backup when there is no database yet. If
// the storage cannot be reached it fails instead of starting empty, because an
// empty start would hide the loss.
func restoreIfEmpty(ctx context.Context, b Blobs, path string) error {
	if _, err := os.Stat(path); err == nil || b == nil {
		return nil
	}
	var keys []string
	var err error
	for i := 0; i < 60; i++ {
		if keys, err = b.List(ctx, backupPrefix); err == nil {
			break
		}
		log.Printf("no database yet, waiting for the backup storage: %v", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	if err != nil {
		return fmt.Errorf("backup storage not reachable: %w", err)
	}
	if len(keys) == 0 {
		log.Print("no backup found, starting with an empty database")
		return nil
	}
	key := keys[len(keys)-1]
	r, err := b.Get(ctx, key)
	if err != nil {
		return err
	}
	defer r.Close()
	tmp := path + ".restore"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	log.Printf("restored %s", key)
	return os.Rename(tmp, path)
}

func (a *App) dailyLoop(ctx context.Context) {
	if a.blobs == nil {
		return
	}
	for {
		var last string
		a.st.db.QueryRow(`SELECT v FROM meta WHERE k='last_backup'`).Scan(&last)
		today := time.Now().UTC().Format("2006-01-02")
		if last != today {
			if err := a.daily(ctx); err != nil {
				log.Printf("daily job failed, trying again in an hour: %v", err)
			} else if _, err := a.st.db.Exec(`INSERT INTO meta VALUES('last_backup',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, today); err != nil {
				log.Print(err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

func (a *App) daily(ctx context.Context) error {
	if err := backup(ctx, a.st.db, a.blobs); err != nil {
		return err
	}
	if err := a.st.dropPreviews(); err != nil {
		return err
	}
	keys, err := a.st.purge()
	if err != nil {
		return err
	}
	for _, k := range keys {
		if err := a.blobs.Delete(ctx, k); err != nil {
			return err
		}
		if _, err := a.st.db.Exec(`DELETE FROM orphans WHERE key=?`, k); err != nil {
			return err
		}
	}
	return nil
}
