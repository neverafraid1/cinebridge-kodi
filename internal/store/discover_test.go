package store

import (
	"context"
	"testing"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

func TestDiscoveryAPIs(t *testing.T) {
	ctx := context.Background()
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err = db.SaveLibraries(ctx, "a", "s", "Server", []media.Section{
		{Key: "1", Type: "movie", Title: "Movies"},
		{Key: "2", Type: "show", Title: "Shows"},
	}); err != nil {
		t.Fatal(err)
	}

	// Movies with collections, 4K media, ratings, and ClearLogo
	mList := List{Scope: "a", Server: "s", Kind: "movie", Key: "1", Section: "1"}
	scan, err := db.Begin(ctx, mList)
	if err != nil {
		t.Fatal(err)
	}
	movies := []media.Item{
		{RatingKey: "10", Type: "movie", Title: "007: GoldenEye", Year: 1995, AudienceRating: 8.1, ClearLogo: "/library/metadata/10/clearLogo/1", Collection: []media.Tag{{Tag: "007 Collection"}}, Media: []media.MediaInfo{{Width: 3840, Height: 2160}}},
		{RatingKey: "11", Type: "movie", Title: "007: Tomorrow Never Dies", Year: 1997, AudienceRating: 7.9, ClearLogo: "/library/metadata/11/clearLogo/2", Collection: []media.Tag{{Tag: "007 Collection"}}, Media: []media.MediaInfo{{Width: 1920, Height: 1080}}},
		{RatingKey: "12", Type: "movie", Title: "Watched Classic", Year: 2000, AudienceRating: 9.0, ViewCount: 1},
	}
	if err = db.Append(ctx, scan, movies); err != nil {
		t.Fatal(err)
	}
	if err = db.Finish(ctx, scan); err != nil {
		t.Fatal(err)
	}

	// ClearLogos batch
	logos, err := db.ClearLogos(ctx, "a", "s", []string{"10", "11", "12", "10"})
	if err != nil || logos["10"] != "/library/metadata/10/clearLogo/1" || logos["11"] != "/library/metadata/11/clearLogo/2" || logos["12"] != "" {
		t.Fatalf("unexpected logos: %+v err=%v", logos, err)
	}

	// 4K filter
	uhd, err := db.QueryPage(ctx, mList, media.Query{Kind: "movie", Key: "1", Filter: "uhd", Size: 20})
	if err != nil || len(uhd.Items) != 1 || uhd.Items[0].RatingKey != "10" {
		t.Fatalf("unexpected uhd filter: %+v err=%v", uhd, err)
	}

	// CollectionItems
	col, err := db.CollectionItems(ctx, "a", "s", "movie", "007 Collection", "10", 16)
	if err != nil || len(col.Items) != 1 || col.Items[0].RatingKey != "11" {
		t.Fatalf("unexpected collection items: %+v err=%v", col, err)
	}

	// RandomItem (defaults to unwatched)
	randItem, err := db.RandomItem(ctx, mList, media.Query{Kind: "movie", Key: "1", Size: 1})
	if err != nil || (randItem.RatingKey != "10" && randItem.RatingKey != "11") {
		t.Fatalf("unexpected random item: %+v err=%v", randItem, err)
	}

	// CuratedHub top_unwatched
	top, err := db.CuratedHub(ctx, "a", "s", "top_unwatched", 20261216, 0, 10)
	if err != nil || len(top.Items) != 2 {
		t.Fatalf("unexpected top_unwatched: %+v err=%v", top, err)
	}

	// NextEpisode & NextUpForShow
	s1Idx, ep1Idx, ep2Idx := 1, 1, 2
	sScan, _ := db.Begin(ctx, List{Scope: "a", Server: "s", Kind: "season", Key: "100", Section: "2"})
	_ = db.Append(ctx, sScan, []media.Item{{RatingKey: "200", Type: "season", Title: "Season 1", Index: &s1Idx}})
	eScan, _ := db.Begin(ctx, List{Scope: "a", Server: "s", Kind: "episode", Key: "200", Section: "2"})
	_ = db.Append(ctx, eScan, []media.Item{
		{RatingKey: "301", Type: "episode", Title: "Ep 1", ParentIndex: &s1Idx, Index: &ep1Idx, ViewCount: 1},
		{RatingKey: "302", Type: "episode", Title: "Ep 2", ParentIndex: &s1Idx, Index: &ep2Idx},
	})
	if err = db.FinishBatch(ctx, []*Scan{sScan, eScan}); err != nil {
		t.Fatal(err)
	}
	nextEp, err := db.NextEpisode(ctx, "a", "s", "100", 1, 1)
	if err != nil || nextEp.RatingKey != "302" {
		t.Fatalf("unexpected NextEpisode: %+v err=%v", nextEp, err)
	}
	nextUp, err := db.NextUpForShow(ctx, "a", "s", "100")
	if err != nil || nextUp.RatingKey != "302" {
		t.Fatalf("unexpected NextUpForShow: %+v err=%v", nextUp, err)
	}
}
