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
	if _, e = db.Queue(ctx, r); e != nil {
		t.Fatal(e)
	}
	r.Seq = 2
	r.Offset = 3000
	r.Base.Offset = 9999
	p, e := db.Queue(ctx, r)
	if e != nil || p.Offset != 3000 || p.Base.Offset != 500 {
		t.Fatal(p, e)
	}
	r.Seq = 1
	r.Offset = 0
	if _, e = db.Queue(ctx, r); e == nil {
		t.Fatal("stale event yielded a record")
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

func TestLocalCatalogueQueries(t *testing.T) {
	ctx := context.Background()
	db, e := Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	l := List{Scope: "a", Server: "s", Kind: "movie", Key: "1", Section: "1"}
	scan, e := db.Begin(ctx, l)
	if e != nil {
		t.Fatal(e)
	}
	items := []plex.Item{{RatingKey: "2", Type: "movie", Title: "Movie 100%", Year: 2020, AddedAt: 2, ViewOffset: 3000, Genre: []plex.Tag{{Tag: "动作"}, {Tag: "科幻"}}}, {RatingKey: "3", Type: "movie", Title: "Film", Year: 2024, AddedAt: 1, ViewCount: 1}}
	if e = db.Append(ctx, scan, items); e != nil {
		t.Fatal(e)
	}
	if e = db.Finish(ctx, scan); e != nil {
		t.Fatal(e)
	}
	if e = db.SaveLibraries(ctx, "a", "s", "Server", []plex.Section{{Type: "movie", Key: "1"}}); e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct{ search, sort, filter, want string }{
		{"movie 100%", "", "", "2"}, {"", "year", "", "3"}, {"", "recent", "", "2"}, {"", "title", "", "3"}, {"", "", "watched", "3"}, {"", "", "unwatched", "2"}, {"", "", "progress", "2"},
	} {
		q := plex.Query{Kind: l.Kind, Key: l.Key, Size: 1, Search: tc.search, Sort: tc.sort, Filter: tc.filter}
		p, err := db.QueryPage(ctx, l, q)
		if err != nil || len(p.Items) != 1 || p.Items[0].RatingKey != tc.want {
			t.Fatal(tc, p, err)
		}
		if tc.sort != "" && p.Next != 1 {
			t.Fatal("missing next page")
		}
	}
	genres, e := db.Genres(ctx, l, 0, 1)
	if e != nil || len(genres.Items) != 1 || genres.Next != 1 || genres.Items[0].RatingKey != "local:动作" {
		t.Fatal(genres, e)
	}
	filtered, e := db.QueryPage(ctx, l, plex.Query{Kind: "movie", Key: "1", LocalGenre: "动作", Size: 50})
	if e != nil || len(filtered.Items) != 1 || filtered.Items[0].RatingKey != "2" {
		t.Fatal(filtered, e)
	}
	got, e := db.Item(ctx, "a", "s", "2")
	if e != nil || got.ViewOffset != 3000 {
		t.Fatal(got, e)
	}
	if _, e = db.Item(ctx, "b", "s", "2"); e != ErrMissing {
		t.Fatal("wrong account")
	}
	if e = db.SetSelection(ctx, "a", "s", Selection{}); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Item(ctx, "a", "s", "2"); e != ErrMissing {
		t.Fatal("online-only read")
	}
	if e = db.ClearScope(ctx, "a"); e != nil {
		t.Fatal(e)
	}
	if _, _, e = db.Libraries(ctx, "a", "s"); e != ErrMissing {
		t.Fatal("catalogue survived sign out")
	}
}

func TestPosterSelection(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	libs := []plex.Section{{Key: "1", Type: "movie"}, {Key: "2", Type: "show"}, {Key: "3", Type: "movie"}}
	if err = db.SaveLibraries(ctx, "a", "s", "name", libs); err != nil {
		t.Fatal(err)
	}
	if err = db.SetSelection(ctx, "a", "s", Selection{"1", "2"}); err != nil {
		t.Fatal(err)
	}
	for _, lib := range libs {
		l := List{Scope: "a", Server: "s", Kind: lib.Type, Key: lib.Key, Section: lib.Key}
		for _, thumb := range []string{lib.Key, "pending"} {
			g, err := db.Begin(ctx, l)
			if err != nil {
				t.Fatal(err)
			}
			if err = db.Append(ctx, g, []plex.Item{{Type: lib.Type, RatingKey: lib.Key, Thumb: thumb, Art: "backdrop", ParentThumb: "parent"}}); err != nil {
				t.Fatal(err)
			}
			if thumb != "pending" {
				if err = db.Finish(ctx, g); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	paths, err := db.PosterPaths(ctx, "a", "s")
	if err != nil || len(paths) != 2 || paths[0] != "1" || paths[1] != "2" {
		t.Fatal(paths, err)
	}
}

func TestFilmography(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sections := []plex.Section{{Key: "1", Type: "movie"}, {Key: "2", Type: "show"}, {Key: "3", Type: "movie"}}
	if err = db.SaveLibraries(ctx, "a", "s", "server", sections); err != nil {
		t.Fatal(err)
	}
	if err = db.SetSelection(ctx, "a", "s", Selection{"1", "2", "4"}); err != nil {
		t.Fatal(err)
	}
	for _, l := range []List{
		{Scope: "a", Server: "s", Kind: "movie", Key: "1"},
		{Scope: "a", Server: "s", Kind: "show", Key: "2"},
		{Scope: "a", Server: "s", Kind: "movie", Key: "3"},
		{Scope: "a", Server: "s", Kind: "movie", Key: "4"},
		{Scope: "a", Server: "other", Kind: "movie", Key: "1"},
		{Scope: "other", Server: "s", Kind: "movie", Key: "1"},
	} {
		l.Section = l.Key
		scan, e := db.Begin(ctx, l)
		if e != nil {
			t.Fatal(e)
		}
		items := []plex.Item{
			{RatingKey: l.Key, Type: l.Kind, Role: []plex.Person{{Tag: "林 & 李"}, {Tag: "林 & 李"}}},
			{RatingKey: "9", Type: l.Kind, Title: "林 & 李", Role: []plex.Person{{Tag: "林 & 李明"}}},
		}
		if e = db.Append(ctx, scan, items); e != nil {
			t.Fatal(e)
		}
		if e = db.Finish(ctx, scan); e != nil {
			t.Fatal(e)
		}
	}
	for i, key := range []string{"1", "2"} {
		p, e := db.Filmography(ctx, "a", "s", "林 & 李", "", i, 1)
		if e != nil || len(p.Items) != 1 || p.Items[0].RatingKey != key || p.Next != 1-i {
			t.Fatal(p, e)
		}
	}
}
