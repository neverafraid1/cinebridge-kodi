package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/progress"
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
	if err = db.Append(ctx, first, []media.Item{{RatingKey: "1", Type: "movie", Title: "one"}, {RatingKey: "2", Type: "movie", Title: "two"}}); err != nil {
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
	if err = db.Append(ctx, partial, []media.Item{{RatingKey: "3", Type: "movie", Title: "new"}}); err != nil {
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
	if err = db.Append(ctx, second, []media.Item{{RatingKey: "3", Type: "movie", Title: "new"}}); err != nil {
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
		if e = db.Append(ctx, scan, []media.Item{{RatingKey: "5", Type: "movie", Title: "Movie", UserRating: 4}}); e != nil {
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
	if err = db.Append(ctx, scan, []media.Item{{RatingKey: "1", Title: "visible", Type: "movie"}}); err != nil {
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
	items := []media.Item{{RatingKey: "2", Type: "movie", Title: "Movie 100%", Year: 2020, AddedAt: 2, ViewOffset: 3000, Genre: []media.Tag{{Tag: "动作"}, {Tag: "科幻"}}}, {RatingKey: "3", Type: "movie", Title: "Film", Year: 2024, AddedAt: 1, ViewCount: 1}}
	if e = db.Append(ctx, scan, items); e != nil {
		t.Fatal(e)
	}
	if e = db.Finish(ctx, scan); e != nil {
		t.Fatal(e)
	}
	if e = db.SaveLibraries(ctx, "a", "s", "Server", []media.Section{{Type: "movie", Key: "1"}}); e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct{ search, sort, filter, want string }{
		{"movie 100%", "", "", "2"}, {"", "year", "", "3"}, {"", "recent", "", "2"}, {"", "title", "", "3"}, {"", "", "watched", "3"}, {"", "", "unwatched", "2"}, {"", "", "progress", "2"},
	} {
		q := media.Query{Kind: l.Kind, Key: l.Key, Size: 1, Search: tc.search, Sort: tc.sort, Filter: tc.filter}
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
	filtered, e := db.QueryPage(ctx, l, media.Query{Kind: "movie", Key: "1", LocalGenre: "动作", Size: 50})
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
	libs := []media.Section{{Key: "1", Type: "movie"}, {Key: "2", Type: "show"}, {Key: "3", Type: "movie"}}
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
			if err = db.Append(ctx, g, []media.Item{{Type: lib.Type, RatingKey: lib.Key, Thumb: thumb, Art: "backdrop", ParentThumb: "parent"}}); err != nil {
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
	sections := []media.Section{{Key: "1", Type: "movie"}, {Key: "2", Type: "show"}, {Key: "3", Type: "movie"}}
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
		items := []media.Item{
			{RatingKey: l.Key, Type: l.Kind, Role: []media.Person{{Tag: "林 & 李"}, {Tag: "林 & 李"}}},
			{RatingKey: "9", Type: l.Kind, Title: "林 & 李", Role: []media.Person{{Tag: "林 & 李明"}}},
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

func TestJumpIndex(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l := List{Scope: "a", Server: "s", Kind: "movie", Key: "1", Section: "1"}
	scan, err := db.Begin(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	items := []media.Item{
		{RatingKey: "1", Type: "movie", Title: "2046", TitleSort: "2046"},
		{RatingKey: "2", Type: "movie", Title: "阿飞正传", TitleSort: "a fei zheng chuan"},
		{RatingKey: "3", Type: "movie", Title: "A Better Tomorrow", TitleSort: "better tomorrow"},
		{RatingKey: "4", Type: "movie", Title: "霸王别姬", TitleSort: "ba wang bie ji"},
		{RatingKey: "5", Type: "movie", Title: "无名", TitleSort: "wu ming", ViewCount: 1},
	}
	if err = db.Append(ctx, scan, items); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}
	letters, total, err := db.JumpIndex(ctx, l, media.Query{Kind: "movie", Key: "1"})
	if err != nil || total != 5 || len(letters) != 4 {
		t.Fatalf("unexpected jump index: letters=%+v total=%d err=%v", letters, total, err)
	}
	want := []media.JumpLetter{
		{Key: "#", Offset: 0, Count: 1},
		{Key: "A", Offset: 1, Count: 1},
		{Key: "B", Offset: 2, Count: 2},
		{Key: "W", Offset: 4, Count: 1},
	}
	for i := range want {
		if letters[i] != want[i] {
			t.Fatalf("letter %d: got %+v want %+v", i, letters[i], want[i])
		}
	}
	// Verify filter alignment with QueryPage
	filtered, total, err := db.JumpIndex(ctx, l, media.Query{Kind: "movie", Key: "1", Filter: "watched"})
	if err != nil || total != 1 || len(filtered) != 1 || filtered[0].Key != "W" || filtered[0].Offset != 0 {
		t.Fatalf("filtered jump index: letters=%+v total=%d err=%v", filtered, total, err)
	}
}

func TestRelated(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.SaveLibraries(ctx, "a", "s", "Server", []media.Section{{Key: "1", Type: "movie", Title: "Movies"}}); err != nil {
		t.Fatal(err)
	}
	l := List{Scope: "a", Server: "s", Kind: "movie", Key: "1", Section: "1"}
	scan, err := db.Begin(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	items := []media.Item{
		{RatingKey: "10", Type: "movie", Title: "2046", Genre: []media.Tag{{Tag: "剧情"}, {Tag: "科幻"}}, Director: []media.Person{{Tag: "王家卫"}}, Role: []media.Person{{Tag: "梁朝伟"}}},
		{RatingKey: "11", Type: "movie", Title: "花样年华", Genre: []media.Tag{{Tag: "剧情"}}, Director: []media.Person{{Tag: "王家卫"}}, Role: []media.Person{{Tag: "梁朝伟"}}, AudienceRating: 8.8},
		{RatingKey: "12", Type: "movie", Title: "星际穿越", Genre: []media.Tag{{Tag: "科幻"}}, Director: []media.Person{{Tag: "诺兰"}}, AudienceRating: 9.0},
		{RatingKey: "13", Type: "movie", Title: "喜剧片", Genre: []media.Tag{{Tag: "喜剧"}}},
	}
	if err = db.Append(ctx, scan, items); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}
	page, err := db.Related(ctx, "a", "s", "10", 10)
	if err != nil || len(page.Items) != 2 || page.Items[0].RatingKey != "11" || page.Items[1].RatingKey != "12" {
		t.Fatalf("unexpected related results: %+v err=%v", page.Items, err)
	}
	// Deselecting all libraries (online-only mode) must return ErrMissing.
	if err = db.SetSelection(ctx, "a", "s", Selection{}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Related(ctx, "a", "s", "10", 10); err != ErrMissing {
		t.Fatalf("expected ErrMissing in online-only mode, got %v", err)
	}
}

func TestWatchStatePropagationUHDFilterAndUnicodeJumpBucket(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.SaveLibraries(ctx, "a", "s", "Srv", []media.Section{
		{Key: "1", Type: "movie", Title: "Movies"},
		{Key: "2", Type: "show", Title: "Shows"},
	}); err != nil {
		t.Fatal(err)
	}
	// 1. Multi-version UHD filter + trailing Unicode jump bucket
	ml := List{Scope: "a", Server: "s", Section: "1", Kind: "movie", Key: "1"}
	scan, err := db.Begin(ctx, ml)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Append(ctx, scan, []media.Item{
		{RatingKey: "m1", Type: "movie", Title: "Alpha", TitleSort: "alpha", Media: []media.MediaInfo{{Height: 1080}, {Height: 2160}}},
		{RatingKey: "m2", Type: "movie", Title: "白夜行", TitleSort: "白夜行", Media: []media.MediaInfo{{Height: 1080}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}
	uhd, err := db.QueryPage(ctx, ml, media.Query{Kind: "movie", Key: "1", Filter: "uhd", Size: 10})
	if err != nil || len(uhd.Items) != 1 || uhd.Items[0].RatingKey != "m1" {
		t.Fatalf("uhd filter did not match Media[1]: %+v err=%v", uhd.Items, err)
	}
	letters, total, err := db.JumpIndex(ctx, ml, media.Query{Kind: "movie", Key: "1"})
	if err != nil || total != 2 || len(letters) != 2 || letters[0].Key != "A" || letters[1].Key != "…" {
		t.Fatalf("expected A then trailing … bucket: letters=%+v total=%d err=%v", letters, total, err)
	}

	// 2. Episode watch-state propagation updates parent season & grandparent show viewedLeafCount
	flex := func(v int) *media.FlexInt { x := media.FlexInt(v); return &x }
	for _, entry := range []struct {
		l    List
		item media.Item
	}{
		{List{Scope: "a", Server: "s", Section: "2", Kind: "show", Key: "2"}, media.Item{RatingKey: "100", Type: "show", Title: "Show", LeafCount: flex(2), ViewedLeafCount: flex(0)}},
		{List{Scope: "a", Server: "s", Section: "2", Kind: "season", Key: "100"}, media.Item{RatingKey: "101", Type: "season", ParentRatingKey: "100", LeafCount: flex(2), ViewedLeafCount: flex(0)}},
		{List{Scope: "a", Server: "s", Section: "2", Kind: "episode", Key: "101"}, media.Item{RatingKey: "102", Type: "episode", ParentRatingKey: "101", GrandparentRatingKey: "100", ViewCount: 0}},
	} {
		g, e := db.Begin(ctx, entry.l)
		if e != nil {
			t.Fatal(e)
		}
		if e = db.Append(ctx, g, []media.Item{entry.item}); e != nil {
			t.Fatal(e)
		}
		if e = db.Finish(ctx, g); e != nil {
			t.Fatal(e)
		}
	}
	if err = db.UpdateWatchState(ctx, "a", "s", "102", progress.Snapshot{Count: 1}); err != nil {
		t.Fatal(err)
	}
	season, err := db.Item(ctx, "a", "s", "101")
	if err != nil || season.ViewedLeafCount == nil || int(*season.ViewedLeafCount) != 1 {
		t.Fatalf("season viewedLeafCount not incremented: %+v err=%v", season, err)
	}
	show, err := db.Item(ctx, "a", "s", "100")
	if err != nil || show.ViewedLeafCount == nil || int(*show.ViewedLeafCount) != 1 {
		t.Fatalf("show viewedLeafCount not incremented: %+v err=%v", show, err)
	}
	if err = db.UpdateWatchState(ctx, "a", "s", "102", progress.Snapshot{Count: 0}); err != nil {
		t.Fatal(err)
	}
	show, err = db.Item(ctx, "a", "s", "100")
	if err != nil || show.ViewedLeafCount == nil || int(*show.ViewedLeafCount) != 0 {
		t.Fatalf("show viewedLeafCount not decremented: %+v err=%v", show, err)
	}
}

func TestFinishBatchPartialCommitSurvivesAbortBatch(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	allScans := make([]*Scan, 501)
	batches := make([]Batch, 0, 500)
	for i := 0; i < 500; i++ {
		key := fmt.Sprintf("s%d", i)
		sc, e := db.Begin(ctx, List{Scope: "a", Server: "s", Section: "2", Kind: "episode", Key: key})
		if e != nil {
			t.Fatal(e)
		}
		allScans[i] = sc
		batches = append(batches, Batch{
			Scan:  sc,
			Items: []media.Item{{RatingKey: fmt.Sprintf("ep%d", i), Type: "episode", Title: fmt.Sprintf("Ep %d", i)}},
		})
	}
	if err = db.AppendBatch(ctx, batches); err != nil {
		t.Fatal(err)
	}
	// Make scan #500 nil so chunk 0 (0..499) commits cleanly and chunk 1 (500) errors!
	allScans[500] = nil
	if err = db.FinishBatch(ctx, allScans); err == nil {
		t.Fatal("expected second chunk of FinishBatch to fail")
	}
	// Simulate caller defer cleanup on partial batch failure:
	if err = db.AbortBatch(ctx, allScans); err != nil {
		t.Fatal(err)
	}
	for _, probe := range []int{0, 249, 499} {
		pg, e := db.Page(ctx, List{Scope: "a", Server: "s", Section: "2", Kind: "episode", Key: fmt.Sprintf("s%d", probe)}, 0, 10)
		if e != nil || len(pg.Items) != 1 || pg.Items[0].RatingKey != fmt.Sprintf("ep%d", probe) {
			t.Fatalf("committed list %d lost its items after AbortBatch: page=%+v err=%v", probe, pg, e)
		}
	}
}

func TestConcurrentWatchStateDuringScanPreservedInItemMeta(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	l := List{Scope: "a", Server: "s", Section: "1", Kind: "movie", Key: "1"}
	scan, err := db.Begin(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	// 1. AppendBatch stages Movie m1 as unwatched (ViewCount=0, ViewOffset=0).
	if err = db.Append(ctx, scan, []media.Item{
		{RatingKey: "m1", Type: "movie", Title: "Avatar", Duration: 10000, ViewCount: 0},
	}); err != nil {
		t.Fatal(err)
	}
	// 2. While scan is still open, foreground playback marks m1 watched!
	if err = db.UpdateWatchState(ctx, "a", "s", "m1", progress.Snapshot{Count: 1, LastViewed: 500}); err != nil {
		t.Fatal(err)
	}
	// 3. Finish commits the scan and builds item_meta.
	if err = db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}
	got, err := db.Item(ctx, "a", "s", "m1")
	if err != nil || got.ViewCount != 1 {
		t.Fatalf("expected items.data ViewCount=1, got %+v err=%v", got, err)
	}
	watchedShelf, err := db.ShelfPage(ctx, l, media.Query{Kind: "movie", Key: "1", Filter: "watched", Size: 10}, false)
	if err != nil || len(watchedShelf.Items) != 1 || watchedShelf.Items[0].RatingKey != "m1" {
		t.Fatalf("item_meta lost concurrent watched flag during scan: %+v err=%v", watchedShelf, err)
	}
	unwatchedShelf, err := db.ShelfPage(ctx, l, media.Query{Kind: "movie", Key: "1", Filter: "unwatched", Size: 10}, false)
	if err != nil || len(unwatchedShelf.Items) != 0 {
		t.Fatalf("item_meta falsely listed watched m1 in unwatched filter: %+v err=%v", unwatchedShelf, err)
	}
}

func TestPinyinTitleAndPeopleSearchWithLegacyCreditUpgrade(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err = db.SaveLibraries(ctx, "a", "s", "Plex", []media.Section{{Key: "1", Title: "Movies", Type: "movie"}}); err != nil {
		t.Fatal(err)
	}
	l := List{Scope: "a", Server: "s", Section: "1", Kind: "movie", Key: "1"}
	scan, err := db.Begin(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	items := []media.Item{
		{
			RatingKey: "m1", Type: "movie", Title: "星际穿越", OriginalTitle: "Interstellar", Year: 2014,
			Director: []media.Person{{Tag: "克里斯托弗·诺兰"}},
		},
		{
			RatingKey: "m2", Type: "movie", Title: "疯狂动物城2", Year: 2025,
		},
		{
			RatingKey: "m3", Type: "movie", Title: "重庆森林", Year: 1994,
			Role: []media.Person{{Tag: "梁朝伟"}},
		},
		{
			RatingKey: "m4", Type: "movie", Title: "功夫", Year: 2004,
			Director: []media.Person{{Tag: "周星驰"}},
		},
	}
	if err = db.Append(ctx, scan, items); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}

	// Cold-sync Pinyin people search (before SaveCredits runs, via item_tags fallback)
	pplCold, err := db.SearchPeople(ctx, "a", "s", "nl", 10)
	if err != nil || len(pplCold) != 1 || pplCold[0].Tag != "克里斯托弗·诺兰" {
		t.Fatalf("cold SearchPeople(nl) = %+v err=%v", pplCold, err)
	}

	// Title search: initials, prefix, full pinyin, and polyphone (cqsl / zqsl)
	for _, probe := range []struct{ q, want string }{
		{"xjcy", "m1"},
		{"XJ", "m1"},
		{"xingjichuan", "m1"},
		{"fkdw", "m2"},
		{"fkdwc2", "m2"},
		{"cqsl", "m3"},
		{"zqsl", "m3"},
	} {
		pg, e := db.SearchTitles(ctx, "a", "s", probe.q, 0, 10)
		if e != nil || len(pg.Items) == 0 || pg.Items[0].RatingKey != probe.want {
			t.Fatalf("SearchTitles(%q) = %+v err=%v, want top %s", probe.q, pg.Items, e, probe.want)
		}
		shelfPg, e := db.ShelfPage(ctx, l, media.Query{Kind: "movie", Key: "1", Search: probe.q, Size: 10}, false)
		if e != nil || len(shelfPg.Items) == 0 || shelfPg.Items[0].RatingKey != probe.want {
			t.Fatalf("ShelfPage(search=%q) = %+v err=%v, want %s", probe.q, shelfPg.Items, e, probe.want)
		}
	}

	// Enriched credit_names search + legacy non-pinyin credit_names backfill simulation
	if err = db.SaveCredits(ctx, "a", "s", items); err != nil {
		t.Fatal(err)
	}
	for _, probe := range []struct{ q, want string }{
		{"zxc", "周星驰"},
		{"zhouxing", "周星驰"},
		{"nl", "克里斯托弗·诺兰"},
		{"lcw", "梁朝伟"},
	} {
		ppl, e := db.SearchPeople(ctx, "a", "s", probe.q, 10)
		if e != nil || len(ppl) == 0 || ppl[0].Tag != probe.want {
			t.Fatalf("SearchPeople(%q) = %+v err=%v, want %s", probe.q, ppl, e, probe.want)
		}
	}

	// Simulate pre-v0.4.14 credit_names row without Pinyin tokens and verify backfill upgrades it
	if _, err = db.db.ExecContext(ctx, `UPDATE credit_names SET tag_low='周星驰' WHERE tag='周星驰'`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.db.ExecContext(ctx, `INSERT OR REPLACE INTO meta_state(key,value) VALUES('credit_names_backfilled','1')`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.db.ExecContext(ctx, `DELETE FROM meta_state WHERE key='credit_names_pinyin_v1'`); err != nil {
		t.Fatal(err)
	}
	if err = db.BackfillCreditNames(ctx); err != nil {
		t.Fatal(err)
	}
	pplAfter, err := db.SearchPeople(ctx, "a", "s", "zxc", 10)
	if err != nil || len(pplAfter) == 0 || pplAfter[0].Tag != "周星驰" {
		t.Fatalf("SearchPeople(zxc) after legacy backfill = %+v err=%v", pplAfter, err)
	}
}
