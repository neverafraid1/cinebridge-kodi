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

	// Simulate pre-upgrade DB missing credit_names + short_fts and verify BackfillCreditNames rebuilds both.
	if _, err := db.db.ExecContext(ctx, `DELETE FROM credit_names_short_fts WHERE rowid IN (SELECT id_seq FROM credit_names); DELETE FROM credit_names; DELETE FROM meta_state`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := OpenWithProgress(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	var seenProgress []Progress
	if err := db2.BackfillCreditNamesWithProgress(ctx, func(p Progress) { seenProgress = append(seenProgress, p) }); err != nil {
		t.Fatal(err)
	}
	if len(seenProgress) == 0 || seenProgress[len(seenProgress)-1].Percent != 100 {
		t.Fatalf("expected progress ending at 100, got %+v", seenProgress)
	}
	// InitialSyncProgress: online-only vs incomplete vs complete.
	if err := db2.SetSelection(ctx, "a", "s", Selection{}); err != nil {
		t.Fatal(err)
	}
	if _, _, online, err := db2.InitialSyncProgress(ctx, "a", "s"); err != nil || !online {
		t.Fatalf("expected online-only, got online=%v err=%v", online, err)
	}
	if err := db2.SetSelection(ctx, "a", "s", nil); err != nil {
		t.Fatal(err)
	}
	done, total, online, err := db2.InitialSyncProgress(ctx, "a", "s")
	if err != nil || online || done != 0 || total != 2 {
		t.Fatalf("expected 0/2 initial sync, got %d/%d online=%v err=%v", done, total, online, err)
	}
	if err := db2.FinishSection(ctx, "a", "s", "1", "m1", []ListKey{{Kind: "movie", Key: "1"}}, 100); err != nil {
		t.Fatal(err)
	}
	done, total, online, err = db2.InitialSyncProgress(ctx, "a", "s")
	if err != nil || online || done != 1 || total != 2 {
		t.Fatalf("expected 1/2 initial sync, got %d/%d online=%v err=%v", done, total, online, err)
	}
	if err := db2.FinishSection(ctx, "a", "s", "2", "m2", []ListKey{{Kind: "show", Key: "2"}}, 100); err != nil {
		t.Fatal(err)
	}
	done, total, online, err = db2.InitialSyncProgress(ctx, "a", "s")
	if err != nil || online || done != 2 || total != 2 {
		t.Fatalf("expected 2/2 initial sync, got %d/%d online=%v err=%v", done, total, online, err)
	}
	p3, err := db2.SearchPeople(ctx, "a", "s", "dicaprio", 10)
	if err != nil || len(p3) != 1 || p3[0].TagKey != "pk_leo" {
		t.Fatalf("post-backfill SearchPeople('dicaprio') got %+v err=%v", p3, err)
	}
	p4, err := db2.SearchPeople(ctx, "a", "s", "诺兰", 10)
	if err != nil || len(p4) != 1 || p4[0].TagKey != "pk_nolan" {
		t.Fatalf("post-backfill short CJK SearchPeople('诺兰') got %+v err=%v", p4, err)
	}
	// Also simulate upgrading a DB where credit_names exists but short_fts & meta_state are empty.
	if _, err := db2.db.ExecContext(ctx, `DELETE FROM credit_names_short_fts WHERE rowid IN (SELECT id_seq FROM credit_names); DELETE FROM meta_state`); err != nil {
		t.Fatal(err)
	}
	if err := db2.BackfillCreditNames(ctx); err != nil {
		t.Fatal(err)
	}
	p5, err := db2.SearchPeople(ctx, "a", "s", "诺兰", 10)
	if err != nil || len(p5) != 1 || p5[0].TagKey != "pk_nolan" {
		t.Fatalf("post-short-backfill SearchPeople('诺兰') got %+v err=%v", p5, err)
	}
	// ClearScope must clean credit_names, credit_names_fts, credit_names_short_fts, and meta_state.
	if err := db2.ClearScope(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	var cnLeft, ftsLeft, metaLeft int
	_ = db2.read.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_names`).Scan(&cnLeft)
	_ = db2.read.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_names_fts`).Scan(&ftsLeft)
	_ = db2.read.QueryRowContext(ctx, `SELECT COUNT(*) FROM meta_state`).Scan(&metaLeft)
	if cnLeft != 0 || ftsLeft != 0 || metaLeft != 0 {
		t.Fatalf("ClearScope left credit_names=%d credit_names_fts=%d meta_state=%d", cnLeft, ftsLeft, metaLeft)
	}
}

func TestShelfPageProgressLettersAndMetaUpgrade(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLibraries(ctx, "a", "s", "Srv", []media.Section{{Key: "1", Type: "movie", Title: "Movies"}}); err != nil {
		t.Fatal(err)
	}
	ml := List{Scope: "a", Server: "s", Section: "1", Kind: "movie", Key: "1"}
	sc, err := db.Begin(ctx, ml)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Append(ctx, sc, []media.Item{
		{RatingKey: "m1", Type: "movie", Title: "Avatar", TitleSort: "avatar", Year: 2009, Thumb: "/t/1", Art: "/a/1", ClearLogo: "/l/1", Duration: 10000, ViewOffset: 2500},
		{RatingKey: "m2", Type: "movie", Title: "Batman", TitleSort: "batman", Year: 2022, Thumb: "/t/2", Art: "/a/2", Duration: 10000, ViewCount: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(ctx, sc); err != nil {
		t.Fatal(err)
	}
	page, err := db.ShelfPage(ctx, ml, media.Query{Kind: "movie", Key: "1", Start: 0, Size: 20}, true)
	if err != nil || len(page.Items) != 2 || len(page.Letters) != 2 {
		t.Fatalf("ShelfPage got %+v err=%v", page, err)
	}
	if page.Items[0].Title != "Avatar" || page.Items[0].Art != "/a/1" || page.Items[0].Progress != 25 || page.Items[0].ViewCount != 0 {
		t.Fatalf("unexpected m1 card: %+v", page.Items[0])
	}
	if page.Items[1].Title != "Batman" || page.Items[1].Progress != 0 || page.Items[1].ViewCount != 1 {
		t.Fatalf("unexpected m2 card: %+v", page.Items[1])
	}
	if err := db.UpdateWatchState(ctx, "a", "s", "m1", progress.Snapshot{Offset: 7500, Count: 0}); err != nil {
		t.Fatal(err)
	}
	page2, err := db.ShelfPage(ctx, ml, media.Query{Kind: "movie", Key: "1", Start: 0, Size: 20}, false)
	if err != nil || page2.Items[0].Progress != 75 || len(page2.Letters) != 0 {
		t.Fatalf("updated progress not reflected in ShelfPage: %+v err=%v", page2, err)
	}

	// Simulate v0.4.8 item_meta schema (without title, art, progress) and verify Open() drops & backfills it.
	if _, err := db.db.ExecContext(ctx, `DROP TABLE item_meta; CREATE TABLE item_meta(scope TEXT NOT NULL, server TEXT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL, section TEXT NOT NULL, position INTEGER NOT NULL, rating_key TEXT NOT NULL, thumb TEXT NOT NULL DEFAULT '', PRIMARY KEY(scope,server,kind,key,position)) WITHOUT ROWID`); err != nil {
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
	page3, err := db2.ShelfPage(ctx, ml, media.Query{Kind: "movie", Key: "1", Start: 0, Size: 20}, true)
	if err != nil || len(page3.Items) != 2 || page3.Items[0].Title != "Avatar" || page3.Items[0].Art != "/a/1" || page3.Items[0].Progress != 75 {
		t.Fatalf("post-upgrade ShelfPage got %+v err=%v", page3, err)
	}

	// Multi-library shared rating_key: deselecting section 1 must still serve section 2 via Item/SearchTitles,
	// and a rewatched TV show (ViewCount=1, ViewedLeafCount=5/10) must report non-zero Progress on ShelfPage.
	if err := db2.SaveLibraries(ctx, "a", "s", "Srv", []media.Section{
		{Key: "1", Type: "movie", Title: "Movies 1"},
		{Key: "2", Type: "movie", Title: "Movies 2"},
		{Key: "3", Type: "show", Title: "Shows"},
	}); err != nil {
		t.Fatal(err)
	}
	ml2 := List{Scope: "a", Server: "s", Section: "2", Kind: "movie", Key: "2"}
	sc2, _ := db2.Begin(ctx, ml2)
	_ = db2.Append(ctx, sc2, []media.Item{{RatingKey: "m1", Type: "movie", Title: "Avatar Remastered", Year: 2009}})
	if err := db2.Finish(ctx, sc2); err != nil {
		t.Fatal(err)
	}
	flex := func(v int) *media.FlexInt { x := media.FlexInt(v); return &x }
	sl3 := List{Scope: "a", Server: "s", Section: "3", Kind: "show", Key: "3"}
	sc3, _ := db2.Begin(ctx, sl3)
	_ = db2.Append(ctx, sc3, []media.Item{{RatingKey: "sh1", Type: "show", Title: "Severance", ViewCount: 1, LeafCount: flex(10), ViewedLeafCount: flex(5)}})
	if err := db2.Finish(ctx, sc3); err != nil {
		t.Fatal(err)
	}
	if err := db2.SetSelection(ctx, "a", "s", Selection{"2", "3"}); err != nil {
		t.Fatal(err)
	}
	gotItem, err := db2.Item(ctx, "a", "s", "m1")
	if err != nil || gotItem.Title != "Avatar Remastered" {
		t.Fatalf("Item() failed when first section deselected: got=%+v err=%v", gotItem, err)
	}
	hits, err := db2.SearchTitles(ctx, "a", "s", "avatar", 0, 10)
	if err != nil || len(hits.Items) != 1 || hits.Items[0].Title != "Avatar Remastered" {
		t.Fatalf("SearchTitles picked stale deselected section: %+v err=%v", hits.Items, err)
	}
	shShelf, err := db2.ShelfPage(ctx, sl3, media.Query{Kind: "show", Key: "3", Start: 0, Size: 10}, false)
	if err != nil || len(shShelf.Items) != 1 || shShelf.Items[0].Progress != 50 {
		t.Fatalf("expected show progress=50 even when ViewCount=1, got %+v err=%v", shShelf.Items, err)
	}
}
