package store

import (
	"context"
	"testing"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/progress"
)

func TestItemTagsIndexCollectionBackfillAndClear(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveLibraries(ctx, "u", "srv", "MyPlex", []media.Section{{Key: "1", Type: "movie", Title: "Movies"}}); err != nil {
		t.Fatal(err)
	}
	l := List{Scope: "u", Server: "srv", Kind: "movie", Key: "1", Section: "1"}
	scan, err := s.Begin(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	items := []media.Item{
		{RatingKey: "m1", Type: "movie", Title: "Zootopia", Year: 2016, AudienceRating: 8.2,
			Collection: []media.Tag{{Tag: "Zootopia Collection"}},
			Genre:      []media.Tag{{Tag: "Animation"}, {Tag: "Comedy"}},
			Director:   []media.Person{{Tag: "Jared Bush"}}},
		{RatingKey: "m2", Type: "movie", Title: "Zootopia 2", Year: 2025, AudienceRating: 8.5,
			Collection: []media.Tag{{Tag: "Zootopia Collection"}},
			Genre:      []media.Tag{{Tag: "Animation"}, {Tag: "Comedy"}},
			Director:   []media.Person{{Tag: "Jared Bush"}}},
		{RatingKey: "m3", Type: "movie", Title: "Encanto", Year: 2021, AudienceRating: 7.4,
			Genre:    []media.Tag{{Tag: "Animation"}},
			Director: []media.Person{{Tag: "Jared Bush"}}},
	}
	if err := s.Append(ctx, scan, items); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}

	col, err := s.CollectionItems(ctx, "u", "srv", "movie", "Zootopia Collection", "m2", 10)
	if err != nil || len(col.Items) != 1 || col.Items[0].RatingKey != "m1" {
		t.Fatalf("CollectionItems got %+v err=%v", col.Items, err)
	}
	rel, err := s.Related(ctx, "u", "srv", "m2", 10)
	if err != nil || len(rel.Items) != 2 || rel.Items[0].RatingKey != "m1" || rel.Items[1].RatingKey != "m3" {
		t.Fatalf("Related got %+v err=%v", rel.Items, err)
	}

	// Simulate pre-index upgrade where item_tags and item_meta were empty and verify Open() backfills both.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM item_tags; DELETE FROM item_meta`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	col2, err := s2.CollectionItems(ctx, "u", "srv", "movie", "Zootopia Collection", "m1", 10)
	if err != nil || len(col2.Items) != 1 || col2.Items[0].RatingKey != "m2" {
		t.Fatalf("post-backfill CollectionItems got %+v err=%v", col2.Items, err)
	}
	hub, err := s2.CuratedHub(ctx, "u", "srv", "top_unwatched", 12345, 0, 10)
	if err != nil || len(hub.Items) != 2 {
		t.Fatalf("post-backfill CuratedHub got %+v err=%v", hub.Items, err)
	}
	if err := s2.ClearScope(ctx, "u"); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"item_tags", "item_meta"} {
		var left int
		if err := s2.read.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+tbl).Scan(&left); err != nil || left != 0 {
			t.Fatalf("ClearScope left %d %s rows (err=%v)", left, tbl, err)
		}
	}
}

func TestItemMetaWatchStateSyncAndCreditNamesSearch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLibraries(ctx, "a", "s", "Srv", []media.Section{
		{Key: "1", Type: "movie", Title: "Movies"},
		{Key: "2", Type: "show", Title: "Shows"},
	}); err != nil {
		t.Fatal(err)
	}
	ml := List{Scope: "a", Server: "s", Section: "1", Kind: "movie", Key: "1"}
	ms, _ := db.Begin(ctx, ml)
	_ = db.Append(ctx, ms, []media.Item{
		{RatingKey: "m1", Type: "movie", Title: "Inception", OriginalTitle: "Inception", Year: 2010, AudienceRating: 8.8},
		{RatingKey: "m2", Type: "movie", Title: "Interstellar", OriginalTitle: "Interstellar", Year: 2014, AudienceRating: 8.7},
	})
	if err := db.Finish(ctx, ms); err != nil {
		t.Fatal(err)
	}

	// Mark m1 in-progress then watched; verify item_meta reflects changes immediately in QueryPage & CuratedHub.
	if err := db.UpdateWatchState(ctx, "a", "s", "m1", progress.Snapshot{Offset: 5000, Count: 0}); err != nil {
		t.Fatal(err)
	}
	prog, err := db.QueryPage(ctx, ml, media.Query{Kind: "movie", Key: "1", Filter: "progress", Size: 10})
	if err != nil || len(prog.Items) != 1 || prog.Items[0].RatingKey != "m1" {
		t.Fatalf("expected m1 in progress filter: %+v err=%v", prog.Items, err)
	}
	hub, err := db.CuratedHub(ctx, "a", "s", "top_unwatched", 1, 0, 10)
	if err != nil || len(hub.Items) != 1 || hub.Items[0].RatingKey != "m2" {
		t.Fatalf("in-progress m1 should drop out of top_unwatched: %+v err=%v", hub.Items, err)
	}
	if err := db.UpdateWatchState(ctx, "a", "s", "m1", progress.Snapshot{Offset: 0, Count: 1}); err != nil {
		t.Fatal(err)
	}
	watched, err := db.QueryPage(ctx, ml, media.Query{Kind: "movie", Key: "1", Filter: "watched", Size: 10})
	if err != nil || len(watched.Items) != 1 || watched.Items[0].RatingKey != "m1" {
		t.Fatalf("expected m1 in watched filter: %+v err=%v", watched.Items, err)
	}

	// Episode watch propagation must also update show's item_meta watched/in_progress flags.
	flex := func(v int) *media.FlexInt { x := media.FlexInt(v); return &x }
	sl := List{Scope: "a", Server: "s", Section: "2", Kind: "show", Key: "2"}
	for _, entry := range []struct {
		l    List
		item media.Item
	}{
		{sl, media.Item{RatingKey: "100", Type: "show", Title: "Dark", LeafCount: flex(2), ViewedLeafCount: flex(0)}},
		{List{Scope: "a", Server: "s", Section: "2", Kind: "season", Key: "100"}, media.Item{RatingKey: "101", Type: "season", ParentRatingKey: "100", LeafCount: flex(2), ViewedLeafCount: flex(0)}},
		{List{Scope: "a", Server: "s", Section: "2", Kind: "episode", Key: "101"}, media.Item{RatingKey: "102", Type: "episode", ParentRatingKey: "101", GrandparentRatingKey: "100", ViewCount: 0}},
	} {
		sc, _ := db.Begin(ctx, entry.l)
		_ = db.Append(ctx, sc, []media.Item{entry.item})
		if err := db.Finish(ctx, sc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.UpdateWatchState(ctx, "a", "s", "102", progress.Snapshot{Count: 1}); err != nil {
		t.Fatal(err)
	}
	showProg, err := db.QueryPage(ctx, sl, media.Query{Kind: "show", Key: "2", Filter: "progress", Size: 10})
	if err != nil || len(showProg.Items) != 1 || showProg.Items[0].RatingKey != "100" {
		t.Fatalf("expected show 100 in progress filter after 1/2 episodes watched: %+v err=%v", showProg.Items, err)
	}

	// SaveCredits -> SearchPeople (both >=3 runes FTS5 trigram AND <3 runes CJK) + backfill test + ClearUncommitted.
	nolan := media.Person{ID: 7, TagKey: "pk_nolan", Tag: "克里斯托弗·诺兰", Thumb: "/thumb/nolan"}
	leo := media.Person{ID: 8, TagKey: "pk_leo", Tag: "Leonardo DiCaprio"}
	if err := db.SaveCredits(ctx, "a", "s", []media.Item{
		{Type: "movie", RatingKey: "m1", UpdatedAt: 1, Director: []media.Person{nolan}, Role: []media.Person{leo}},
		{Type: "movie", RatingKey: "m2", UpdatedAt: 1, Director: []media.Person{nolan}},
	}); err != nil {
		t.Fatal(err)
	}
	// >= 3 runes FTS5 trigram substring
	p1, err := db.SearchPeople(ctx, "a", "s", "dicaprio", 10)
	if err != nil || len(p1) != 1 || p1[0].TagKey != "pk_leo" {
		t.Fatalf("FTS5 SearchPeople('dicaprio') got %+v err=%v", p1, err)
	}
	// 2-rune CJK middle substring
	p2, err := db.SearchPeople(ctx, "a", "s", "诺兰", 10)
	if err != nil || len(p2) != 1 || p2[0].TagKey != "pk_nolan" || p2[0].Thumb != "/thumb/nolan" {
		t.Fatalf("short CJK SearchPeople('诺兰') got %+v err=%v", p2, err)
	}
	// Verify pending_scan_lists indexed ClearUncommitted removes uncommitted scan without touching committed items.
	orphanScan, _ := db.Begin(ctx, ml)
	_ = db.Append(ctx, orphanScan, []media.Item{{RatingKey: "orphan", Type: "movie", Title: "Orphan"}})
	if err := db.ClearUncommitted(ctx); err != nil {
		t.Fatal(err)
	}
	var orphanLeft int
	if err := db.read.QueryRowContext(ctx, `SELECT COUNT(*) FROM items WHERE rating_key='orphan'`).Scan(&orphanLeft); err != nil || orphanLeft != 0 {
		t.Fatalf("ClearUncommitted left %d orphan rows (err=%v)", orphanLeft, err)
	}

	// Simulate pre-upgrade DB missing credit_names and verify Open() backfills credit_names + FTS5.
	if _, err := db.db.ExecContext(ctx, `DELETE FROM credit_names`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	p3, err := db2.SearchPeople(ctx, "a", "s", "dicaprio", 10)
	if err != nil || len(p3) != 1 || p3[0].TagKey != "pk_leo" {
		t.Fatalf("post-backfill SearchPeople('dicaprio') got %+v err=%v", p3, err)
	}
	// ClearScope must clean credit_names and credit_names_fts via triggers.
	if err := db2.ClearScope(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	var cnLeft, ftsLeft int
	_ = db2.read.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_names`).Scan(&cnLeft)
	_ = db2.read.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_names_fts`).Scan(&ftsLeft)
	if cnLeft != 0 || ftsLeft != 0 {
		t.Fatalf("ClearScope left credit_names=%d credit_names_fts=%d", cnLeft, ftsLeft)
	}
}
