package store

import (
	"context"
	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"testing"
)

func TestCompleteCreditsAndPersonLookup(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLibraries(ctx, "a", "s", "x", []media.Section{{Key: "1", Type: "movie"}, {Key: "2", Type: "movie"}}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"1", "2"} {
		scan, err := db.Begin(ctx, List{Scope: "a", Server: "s", Section: key, Kind: "movie", Key: key})
		if err != nil {
			t.Fatal(err)
		}
		if err = db.Append(ctx, scan, []media.Item{{Type: "movie", RatingKey: "3", Title: "电影", OriginalTitle: "Film", UpdatedAt: 1}}); err != nil {
			t.Fatal(err)
		}
		if err = db.Finish(ctx, scan); err != nil {
			t.Fatal(err)
		}
	}
	if keys, err := db.MissingCredits(ctx, "a", "s", "movie", "1"); err != nil || len(keys) != 1 {
		t.Fatal(keys, err)
	}
	person := media.Person{Tag: "A", TagKey: "person1", Role: "C"}
	full := media.Item{Type: "movie", RatingKey: "3", UpdatedAt: 1, Director: []media.Person{person}, Role: []media.Person{person}, Ratings: []media.Rating{{Image: "imdb://image.rating", Value: 8}}, Media: []media.MediaInfo{{DynamicRange: "Dolby Vision"}}}
	if err = db.SaveCredits(ctx, "a", "s", []media.Item{full}); err != nil {
		t.Fatal(err)
	}
	if keys, err := db.MissingCredits(ctx, "a", "s", "movie", "2"); err != nil || len(keys) != 0 {
		t.Fatal(keys, err)
	}
	got, err := db.Item(ctx, "a", "s", "3")
	if err != nil || !got.FullCredits || len(got.Director) != 1 || got.Role[0].Role != "C" || got.Ratings[0].Value != 8 || got.Media[0].DynamicRange != "Dolby Vision" {
		t.Fatal(got, err)
	}
	for id, n := range map[string]int{"key:person1": 1, "key:person2": 0} {
		page, err := db.Filmography(ctx, "a", "s", "A", id, 0, 12)
		if err != nil || len(page.Items) != n {
			t.Fatal(page, err)
		}
	}
	page, err := db.SearchTitles(ctx, "a", "s", "film", 0, 10)
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	full.Role = nil
	full.Director = nil
	if err = db.SaveCredits(ctx, "a", "s", []media.Item{full}); err != nil {
		t.Fatal(err)
	}
	if err = db.PruneCredits(ctx, "a", "s"); err != nil {
		t.Fatal(err)
	}
	page, err = db.Filmography(ctx, "a", "s", "A", "key:person1", 0, 12)
	if err != nil || len(page.Items) != 0 {
		t.Fatal(page, err)
	}
	if err = db.ClearScope(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"credit_people", "credit_items", "credit_sets"} {
		var count int
		if err = db.read.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal(table, err)
		}
	}
}

func TestClearLogoPersistenceAndMidSyncFilmography(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SaveLibraries(ctx, "a", "s", "srv", []media.Section{{Key: "1", Type: "movie"}}); err != nil {
		t.Fatal(err)
	}
	l := List{Scope: "a", Server: "s", Section: "1", Kind: "movie", Key: "1"}
	scan, err := db.Begin(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	// Movie 10 will get SaveCredits (with ClearLogo + Director); Movie 11 remains mid-sync without credit_items.
	if err = db.Append(ctx, scan, []media.Item{
		{Type: "movie", RatingKey: "10", Title: "Movie A", UpdatedAt: 100},
		{Type: "movie", RatingKey: "11", Title: "Movie B", UpdatedAt: 100, Director: []media.Person{{Tag: "Nolan", TagKey: "p_nolan"}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}
	if err = db.SaveCredits(ctx, "a", "s", []media.Item{{
		Type: "movie", RatingKey: "10", UpdatedAt: 100,
		ClearLogo: "/library/metadata/10/clearLogo/77",
		Director:  []media.Person{{Tag: "Nolan", TagKey: "p_nolan"}},
	}}); err != nil {
		t.Fatal(err)
	}
	// ClearLogo persisted via SaveCredits is returned both by Item() and ClearLogos().
	got, err := db.Item(ctx, "a", "s", "10")
	if err != nil || got.ClearLogo != "/library/metadata/10/clearLogo/77" {
		t.Fatalf("ClearLogo not restored on Item(): %+v err=%v", got, err)
	}
	logos, err := db.ClearLogos(ctx, "a", "s", []string{"10"})
	if err != nil || logos["10"] != "/library/metadata/10/clearLogo/77" {
		t.Fatalf("ClearLogos() did not read credit_items: %+v err=%v", logos, err)
	}
	// Mid-sync Filmography finds BOTH Movie 10 (credit_people) and Movie 11 (unindexed Director JSON).
	page, err := db.Filmography(ctx, "a", "s", "Nolan", "key:p_nolan", 0, 10)
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("mid-sync Filmography missed unindexed title: %+v err=%v", page.Items, err)
	}
	// MissingCredits only returns Movie 11 (does not re-fetch Movie 10 with same UpdatedAt).
	missing, err := db.MissingCredits(ctx, "a", "s", "movie", "1")
	if err != nil || len(missing) != 1 || missing[0] != "11" {
		t.Fatalf("unexpected MissingCredits: %+v err=%v", missing, err)
	}
}
