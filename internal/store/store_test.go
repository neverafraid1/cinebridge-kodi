package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/neverafraid1/plexbridge-kodi/internal/plex"
	"github.com/neverafraid1/plexbridge-kodi/internal/progress"
)

func TestSnapshotsAndIsolation(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l := List{Scope: "account-a", Server: "server", Kind: "movie", Key: "1"}
	first, _ := db.Begin(ctx, l)
	if err = db.Append(ctx, first, []plex.Item{{RatingKey: "1", Type: "movie", Title: "one"}, {RatingKey: "2", Type: "movie", Title: "two"}}); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, first); err != nil {
		t.Fatal(err)
	}
	p, err := db.Page(ctx, l, 0, 1)
	if err != nil || p.Next != 1 || p.Items[0].Title != "one" {
		t.Fatal(p, err)
	}
	partial, _ := db.Begin(ctx, l)
	if err = db.Append(ctx, partial, []plex.Item{{RatingKey: "3", Type: "movie", Title: "new"}}); err != nil {
		t.Fatal(err)
	}
	p, err = db.Page(ctx, l, 0, 50)
	if err != nil || len(p.Items) != 2 || p.Items[0].Title != "one" {
		t.Fatal("partial became visible", p, err)
	}
	if err = db.Abort(ctx, partial); err != nil {
		t.Fatal(err)
	}
	other := l
	other.Scope = "account-b"
	if _, err = db.Page(ctx, other, 0, 1); err != ErrMissing {
		t.Fatal("account scope leaked", err)
	}
	other = l
	other.Server = "other"
	if _, err = db.Page(ctx, other, 0, 1); err != ErrMissing {
		t.Fatal("server scope leaked", err)
	}
	second, _ := db.Begin(ctx, l)
	if err = db.Append(ctx, second, []plex.Item{{RatingKey: "3", Type: "movie", Title: "new"}}); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, second); err != nil {
		t.Fatal(err)
	}
	p, err = db.Page(ctx, l, 0, 50)
	if err != nil || len(p.Items) != 1 || p.Items[0].Title != "new" {
		t.Fatal(p, err)
	}
	if err = db.ClearScope(ctx, l.Scope); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Page(ctx, l, 0, 1); err != ErrMissing {
		t.Fatal(err)
	}
}

func TestRatingUpdateIsScopedAndClearable(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, scope := range []string{"a", "b"} {
		list := List{Scope: scope, Server: "server", Kind: "movie", Key: "1"}
		scan, e := db.Begin(ctx, list)
		if e != nil {
			t.Fatal(e)
		}
		if e = db.Append(ctx, scan, []plex.Item{{RatingKey: "5", Type: "movie", Title: "Movie", UserRating: 4}}); e != nil {
			t.Fatal(e)
		}
		if e = db.Finish(ctx, scan); e != nil {
			t.Fatal(e)
		}
	}
	if err = db.UpdateUserRating(ctx, "a", "server", "5", 8); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		scope    string
		expected float64
	}{{"a", 8}, {"b", 4}} {
		p, e := db.Page(ctx, List{Scope: tc.scope, Server: "server", Kind: "movie", Key: "1"}, 0, 50)
		if e != nil || len(p.Items) != 1 || p.Items[0].UserRating != tc.expected {
			t.Fatal(p, e)
		}
	}
	if err = db.UpdateUserRating(ctx, "a", "server", "5", -1); err != nil {
		t.Fatal(err)
	}
	p, err := db.Page(ctx, List{Scope: "a", Server: "server", Kind: "movie", Key: "1"}, 0, 50)
	if err != nil || p.Items[0].UserRating != 0 {
		t.Fatal(p, err)
	}
}

func TestOutboxPreservesBaseline(t *testing.T) {
	ctx := context.Background()
	db, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	r := progress.Record{ID: "p", Scope: "a", Server: "s", Key: "1", State: "playing", Seq: 1, Offset: 1000, Duration: 10000, Base: progress.Snapshot{Offset: 500, Count: 1, LastViewed: 2}}
	if e = db.Queue(ctx, r); e != nil {
		t.Fatal(e)
	}
	r.Seq = 2
	r.Offset = 3000
	r.Base.Offset = 9999
	if e = db.Queue(ctx, r); e != nil {
		t.Fatal(e)
	}
	p, e := db.Pending(ctx, "p")
	if e != nil || p.Offset != 3000 || p.Base.Offset != 500 {
		t.Fatal(p, e)
	}
	r.Seq = 1
	r.Offset = 0
	if e = db.Queue(ctx, r); e != nil {
		t.Fatal(e)
	}
	p, _ = db.Pending(ctx, "p")
	if p.Seq != 2 || p.Offset != 3000 {
		t.Fatal("older event accepted", p)
	}
	if e = db.Conflict(ctx, "p"); e != nil {
		t.Fatal(e)
	}
	p, _ = db.Pending(ctx, "p")
	if !p.Conflict {
		t.Fatal(p)
	}
	if e = db.Ack(ctx, "p", 1); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Pending(ctx, "p"); e != nil {
		t.Fatal("old ack removed new event", e)
	}
	if e = db.Ack(ctx, "p", 2); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Pending(ctx, "p"); e != ErrMissing {
		t.Fatal(e)
	}
}

func TestPrivatePermissions(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for name, want := range map[string]os.FileMode{dir: 0700, filepath.Join(dir, "library.sqlite3"): 0600} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("permissions %s: %v %v", name, info, err)
		}
	}
}

func TestPageWhileWriterIsBusy(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	l := List{Scope: "a", Server: "s", Kind: "movie", Key: "1", Section: "1"}
	scan, err := db.Begin(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Append(ctx, scan, []plex.Item{{RatingKey: "1", Title: "visible", Type: "movie"}}); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM items"); err != nil {
		t.Fatal(err)
	}
	page, err := db.Page(ctx, l, 0, 50)
	if err != nil || len(page.Items) != 1 || page.Items[0].Title != "visible" {
		t.Fatal("reader blocked or observed uncommitted write", err)
	}
}
