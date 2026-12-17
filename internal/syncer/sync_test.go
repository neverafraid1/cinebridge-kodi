package syncer

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
)

type fake struct{ fail bool }

func (f fake) Sections(context.Context, media.Server) ([]media.Section, error) {
	return []media.Section{{Key: "1", Type: "show"}}, nil
}
func (f fake) Page(_ context.Context, _ media.Server, q media.Query) (media.Page, error) {
	if f.fail && q.Kind == "season" {
		return media.Page{}, errors.New("offline")
	}
	var item media.Item
	switch q.Kind {
	case "show":
		item = media.Item{RatingKey: "2", Type: "show", Title: "show"}
	case "season":
		item = media.Item{RatingKey: "3", Type: "season", Title: "season"}
	case "episode":
		item = media.Item{RatingKey: "4", Type: "episode", Title: "episode"}
	}
	return media.Page{Items: []media.Item{item}, Size: q.Size}, nil
}
func TestTreeAndFailedRefresh(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	s := media.Server{ClientIdentifier: "server"}
	stats, e := Run(ctx, fake{}, db, "account", s)
	if e != nil || stats.Lists != 3 || stats.Items != 3 {
		t.Fatal(stats, e)
	}
	l := store.List{Scope: "account", Server: "server", Kind: "season", Key: "2"}
	p, e := db.Page(ctx, l, 0, 50)
	if e != nil || len(p.Items) != 1 {
		t.Fatal(p, e)
	}
	if _, e = Run(ctx, fake{true}, db, "account", s); e == nil {
		t.Fatal("expected failure")
	}
	p, e = db.Page(ctx, l, 0, 50)
	if e != nil || len(p.Items) != 1 {
		t.Fatal("old list lost", p, e)
	}
}

type countedSource struct {
	marker int64
	pages  int
}

type refreshingSource struct{ pages []string }

func (f *refreshingSource) Sections(context.Context, media.Server) ([]media.Section, error) {
	return []media.Section{{Key: "1", Type: "movie", Refreshing: true}, {Key: "2", Type: "movie"}}, nil
}

func (f *refreshingSource) Page(_ context.Context, _ media.Server, q media.Query) (media.Page, error) {
	f.pages = append(f.pages, q.Key)
	return media.Page{Items: []media.Item{{RatingKey: "7", Type: "movie"}}, Size: q.Size}, nil
}

func TestRefreshingSectionDoesNotBlockOthers(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	src := &refreshingSource{}
	stats, err := Run(ctx, src, db, "account", media.Server{ClientIdentifier: "server"})
	if err == nil || stats.Lists != 1 || len(src.pages) != 1 || src.pages[0] != "2" {
		t.Fatalf("refresh should be reported after syncing other libraries: stats=%+v pages=%v err=%v", stats, src.pages, err)
	}
	page, err := db.Page(ctx, store.List{Scope: "account", Server: "server", Kind: "movie", Key: "2"}, 0, 50)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("available library not saved: page=%+v err=%v", page, err)
	}
}

func (f *countedSource) Sections(context.Context, media.Server) ([]media.Section, error) {
	return []media.Section{{Key: "1", Type: "movie", ContentChangedAt: f.marker}}, nil
}
func (f *countedSource) Page(_ context.Context, _ media.Server, q media.Query) (media.Page, error) {
	f.pages++
	return media.Page{Items: []media.Item{{RatingKey: "7", Type: "movie", Title: "film"}}, Size: q.Size}, nil
}
func TestSectionChangeMarker(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	f := &countedSource{marker: 1}
	srv := media.Server{ClientIdentifier: "s"}
	if _, e = Run(ctx, f, db, "a", srv); e != nil || f.pages != 1 {
		t.Fatal(e, f.pages)
	}
	if _, e = Run(ctx, f, db, "a", srv); e != nil || f.pages != 1 {
		t.Fatal("unchanged section rescanned", e, f.pages)
	}
	f.marker = 2
	if _, e = Run(ctx, f, db, "a", srv); e != nil || f.pages != 2 {
		t.Fatal("changed section skipped", e, f.pages)
	}
	if _, e = Run(ctx, f, db, "b", srv); e != nil || f.pages != 3 {
		t.Fatal("account scope leaked", e, f.pages)
	}
}

type bulkFake struct {
	fallback int
	bulk     int
	missing  bool
}

func (f *bulkFake) Sections(context.Context, media.Server) ([]media.Section, error) {
	return []media.Section{{Key: "1", Type: "show", ContentChangedAt: 1}}, nil
}
func (f *bulkFake) Page(_ context.Context, _ media.Server, q media.Query) (media.Page, error) {
	f.fallback++
	switch q.Kind {
	case "show":
		return media.Page{Items: []media.Item{{RatingKey: "10", Type: "show", Title: "show"}, {RatingKey: "11", Type: "show", Title: "empty"}}, Size: 50}, nil
	case "season":
		return media.Page{Items: []media.Item{{RatingKey: "20", Type: "season", Title: "season"}}, Size: 50}, nil
	case "episode":
		return media.Page{Items: []media.Item{{RatingKey: "30", Type: "episode", Title: "episode"}}, Size: 50}, nil
	}
	return media.Page{}, nil
}
func (f *bulkFake) BulkChildren(_ context.Context, _ media.Server, section, kind string, start, size int) (media.Page, error) {
	f.bulk++
	if f.missing {
		return media.Page{}, errors.New("unsupported")
	}
	switch kind {
	case "season":
		return media.Page{Items: []media.Item{{RatingKey: "20", ParentRatingKey: "10", Type: "season", Title: "season"}}, Size: size}, nil
	case "episode":
		return media.Page{Items: []media.Item{{RatingKey: "30", ParentRatingKey: "20", Type: "episode", Title: "episode"}}, Size: size}, nil
	}
	return media.Page{}, nil
}
func TestBulkFailureStopsWithoutIndividualRequests(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint(missing), func(t *testing.T) {
			ctx := context.Background()
			db, e := store.Open(t.TempDir())
			if e != nil {
				t.Fatal(e)
			}
			defer db.Close()
			f := &bulkFake{missing: missing}
			srv := media.Server{ClientIdentifier: "server"}
			_, e = Run(ctx, f, db, "a", srv)
			if missing {
				if e == nil || f.bulk != 1 || f.fallback != 1 {
					t.Fatalf("err=%v bulk=%d individual=%d", e, f.bulk, f.fallback)
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			if f.bulk != 2 || f.fallback != 1 {
				t.Fatalf("bulk=%d individual=%d", f.bulk, f.fallback)
			}
			p, e := db.Page(ctx, store.List{Scope: "a", Server: "server", Kind: "episode", Key: "20"}, 0, 50)
			if e != nil || len(p.Items) != 1 || p.Items[0].RatingKey != "30" {
				t.Fatal(p, e)
			}
			p, e = db.Page(ctx, store.List{Scope: "a", Server: "server", Kind: "season", Key: "11"}, 0, 50)
			if e != nil || len(p.Items) != 0 {
				t.Fatal("empty show not recorded", p, e)
			}
		})
	}
}

type disappearingShow struct {
	empty, fail bool
	marker      int64
}

func (f *disappearingShow) Sections(context.Context, media.Server) ([]media.Section, error) {
	return []media.Section{{Key: "1", Type: "show", ContentChangedAt: f.marker}}, nil
}
func (f *disappearingShow) Page(_ context.Context, _ media.Server, q media.Query) (media.Page, error) {
	if f.fail {
		return media.Page{}, errors.New("interrupted")
	}
	if f.empty {
		return media.Page{Items: []media.Item{}, Size: 50}, nil
	}
	switch q.Kind {
	case "show":
		return media.Page{Items: []media.Item{{RatingKey: "10", Type: "show", Title: "show"}}, Size: 50}, nil
	case "season":
		return media.Page{Items: []media.Item{{RatingKey: "20", Type: "season", Title: "season"}}, Size: 50}, nil
	case "episode":
		return media.Page{Items: []media.Item{{RatingKey: "30", Type: "episode", Title: "episode"}}, Size: 50}, nil
	}
	return media.Page{}, nil
}
func TestRemovedShowsPrunedOnlyAfterSuccessfulScan(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	f := &disappearingShow{marker: 1}
	srv := media.Server{ClientIdentifier: "s"}
	if _, e = Run(ctx, f, db, "a", srv); e != nil {
		t.Fatal(e)
	}
	old := store.List{Scope: "a", Server: "s", Kind: "season", Key: "10"}
	f.marker = 2
	f.fail = true
	if _, e = Run(ctx, f, db, "a", srv); e == nil {
		t.Fatal("expected interrupted scan")
	}
	if _, e = db.Page(ctx, old, 0, 50); e != nil {
		t.Fatal("interrupted scan removed data", e)
	}
	f.fail = false
	f.empty = true
	if _, e = Run(ctx, f, db, "a", srv); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Page(ctx, old, 0, 50); e != store.ErrMissing {
		t.Fatal("deleted show retained", e)
	}
}

type deltaFake struct {
	fail             bool
	marker           int64
	changed, deleted bool
	calls            map[string]int
}

func (f *deltaFake) Sections(context.Context, media.Server) ([]media.Section, error) {
	return []media.Section{{Key: "1", Type: "show", ContentChangedAt: f.marker}}, nil
}
func (f *deltaFake) Page(_ context.Context, _ media.Server, q media.Query) (media.Page, error) {
	f.calls[q.Kind+q.Key]++
	switch q.Kind {
	case "show":
		return media.Page{Items: []media.Item{{RatingKey: "10", Type: "show", Title: "one"}, {RatingKey: "11", Type: "show", Title: "two"}}, Size: 50}, nil
	case "season":
		if q.Key == "10" {
			return media.Page{Items: []media.Item{{RatingKey: "20", Type: "season", Title: "s1"}}, Size: 50}, nil
		}
		if f.deleted {
			return media.Page{Items: []media.Item{}, Size: 50}, nil
		}
		return media.Page{Items: []media.Item{{RatingKey: "21", Type: "season", Title: "s2"}}, Size: 50}, nil
	case "episode":
		return media.Page{Items: []media.Item{{RatingKey: map[string]string{"20": "30", "21": "31"}[q.Key], Type: "episode", Title: "episode"}}, Size: 50}, nil
	}
	return media.Page{}, nil
}
func (f *deltaFake) Changes(_ context.Context, _ media.Server, _, kind string, _ int64) ([]media.Change, error) {
	if f.fail {
		return nil, media.ErrUnavailable
	}
	if f.changed && kind == "episode" {
		return []media.Change{{Kind: "episode", Key: "30", Parent: "20", Grandparent: "10"}}, nil
	}
	return nil, nil
}
func TestIncrementalRefreshAndDeletionFallback(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	f := &deltaFake{marker: 1, calls: map[string]int{}}
	srv := media.Server{ClientIdentifier: "s"}
	if _, e = Run(ctx, f, db, "a", srv); e != nil {
		t.Fatal(e)
	}
	f.calls = map[string]int{}
	f.fail = true
	if _, e = Run(ctx, f, db, "a", srv); e != media.ErrUnavailable || len(f.calls) != 0 {
		t.Fatal("failed delta triggered full scan", e, f.calls)
	}
	f.fail = false
	f.changed = true
	f.marker = 2
	if _, e = Run(ctx, f, db, "a", srv); e != nil {
		t.Fatal(e)
	}
	if f.calls["episode20"] != 1 || f.calls["episode21"] != 0 || f.calls["season10"] != 1 {
		t.Fatal("incremental touched wrong lists", f.calls)
	}
	f.calls = map[string]int{}
	f.marker = 3
	f.changed = false
	f.deleted = true
	if _, e = Run(ctx, f, db, "a", srv); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Page(ctx, store.List{Scope: "a", Server: "s", Kind: "episode", Key: "21"}, 0, 50); e != store.ErrMissing {
		t.Fatal("deleted season retained", e)
	}
}

type truncated struct{ fake }

func (truncated) Page(_ context.Context, _ media.Server, q media.Query) (media.Page, error) {
	total := 2
	if q.Start == 0 {
		return media.Page{Items: []media.Item{{RatingKey: "9", Type: "show", Title: "new"}}, Next: 1, Size: 1, Total: &total}, nil
	}
	return media.Page{Start: 1, Total: &total}, nil
}
func TestIncompleteRefreshPreservesOldList(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	srv := media.Server{ClientIdentifier: "s"}
	if _, e = Run(ctx, fake{}, db, "a", srv); e != nil {
		t.Fatal(e)
	}
	if _, e = Run(ctx, truncated{}, db, "a", srv); e == nil {
		t.Fatal("accepted truncated refresh")
	}
	page, e := db.Page(ctx, store.List{Scope: "a", Server: "s", Kind: "show", Key: "1"}, 0, 50)
	if e != nil || len(page.Items) != 1 || page.Items[0].RatingKey != "2" {
		t.Fatal("lost prior catalogue")
	}
}

func TestLibrarySelection(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetSelection(ctx, "account", "server", store.Selection{"2"}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, pair := range [][2]string{{"other", "server"}, {"account", "other"}} {
		if sel, ok, e := db.Selection(ctx, pair[0], pair[1]); e != nil || ok || sel != nil {
			t.Fatal("selection leaked", sel, ok, e)
		}
	}
	src := &refreshingSource{}
	srv := media.Server{ClientIdentifier: "server"}
	if _, e := Run(ctx, src, db, "account", srv); e != nil || len(src.pages) != 1 || src.pages[0] != "2" {
		t.Fatal(src.pages, e)
	}
	if e := db.SetSelection(ctx, "account", "server", store.Selection{}); e != nil {
		t.Fatal(e)
	}
	if _, e := Run(ctx, src, db, "account", srv); e != nil || len(src.pages) != 1 {
		t.Fatal(src.pages, e)
	}
	if e := db.ClearScope(ctx, "account"); e != nil {
		t.Fatal(e)
	}
	if sel, ok, e := db.Selection(ctx, "account", "server"); e != nil || ok || sel != nil {
		t.Fatal(sel, ok, e)
	}
}

func TestTimelineRefreshRespectsSectionAndDeletion(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	f := &deltaFake{marker: 1, calls: map[string]int{}}
	srv := media.Server{ClientIdentifier: "s"}
	if _, e = Run(ctx, f, db, "a", srv); e != nil {
		t.Fatal(e)
	}
	f.calls = map[string]int{}
	f.changed = true
	if _, e = Refresh(ctx, f, db, "a", srv, map[string]bool{"2": false}, nil); e != nil || len(f.calls) != 0 {
		t.Fatal("touched unrelated library", e, f.calls)
	}
	if _, e = Refresh(ctx, f, db, "a", srv, map[string]bool{"1": false}, nil); e != nil || f.calls["episode20"] != 1 || f.calls["episode21"] != 0 {
		t.Fatal("incremental event", e, f.calls)
	}
	f.changed = false
	f.deleted = true
	if _, e = Refresh(ctx, f, db, "a", srv, map[string]bool{"1": true}, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Item(ctx, "a", "s", "31"); e != store.ErrMissing {
		t.Fatal("deleted item persisted with same marker", e)
	}
}

type overlapDeltaFake struct {
	marker    int64
	updatedAt int64
	pageCalls int
}

func (f *overlapDeltaFake) Sections(context.Context, media.Server) ([]media.Section, error) {
	return []media.Section{{Key: "1", Type: "movie", ContentChangedAt: f.marker}}, nil
}

func (f *overlapDeltaFake) Page(_ context.Context, _ media.Server, _ media.Query) (media.Page, error) {
	f.pageCalls++
	return media.Page{
		Items: []media.Item{{RatingKey: "m1", Type: "movie", Title: "Movie", UpdatedAt: f.updatedAt}},
		Size:  50,
	}, nil
}

func (f *overlapDeltaFake) Changes(_ context.Context, _ media.Server, _, kind string, _ int64) ([]media.Change, error) {
	if kind == "movie" {
		return []media.Change{{Kind: "movie", Key: "m1", UpdatedAt: f.updatedAt}}, nil
	}
	return nil, nil
}

func TestOverlapDeltaSkipsAlreadyStoredUpdatedAt(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	f := &overlapDeltaFake{marker: 10, updatedAt: 1000}
	srv := media.Server{ClientIdentifier: "s"}
	if _, err = Run(ctx, f, db, "a", srv); err != nil || f.pageCalls != 1 {
		t.Fatalf("initial run failed: calls=%d err=%v", f.pageCalls, err)
	}
	// Second poll in 1h overlap window returns the exact same UpdatedAt=1000 and same marker:
	// must NOT re-scan the movie section!
	f.pageCalls = 0
	if _, err = Run(ctx, f, db, "a", srv); err != nil || f.pageCalls != 0 {
		t.Fatalf("overlap window redundantly rescanned unchanged item: calls=%d err=%v", f.pageCalls, err)
	}
	// When UpdatedAt advances to 2000, incremental MUST rescan!
	f.updatedAt = 2000
	if _, err = Run(ctx, f, db, "a", srv); err != nil || f.pageCalls != 1 {
		t.Fatalf("newer UpdatedAt did not trigger incremental scan: calls=%d err=%v", f.pageCalls, err)
	}
}
