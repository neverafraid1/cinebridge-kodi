package main

import (
	"context"
	"errors"

	"testing"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/progress"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
)

type progressFake struct {
	remote media.PlaybackDetails
	sends  int
	fail   bool
}

func TestRecoverySkipsActivePlayback(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := progress.Record{ID: "active", Scope: "a", Server: "s", Key: "1", State: "playing", Seq: 1, Offset: 100, Duration: 1000}
	if _, err := db.Queue(ctx, r); err != nil {
		t.Fatal(err)
	}
	api := &progressFake{}
	guard := &itemLocks{}
	recoverPendingWithGuard(ctx, db, api, "a", media.Server{ClientIdentifier: "s"}, guard, func(record progress.Record) bool { return record.Key == "1" })
	if _, err := db.Pending(ctx, "active"); err != nil || api.sends != 0 {
		t.Fatalf("active playback was replayed: sends=%d err=%v", api.sends, err)
	}
	recoverPendingWithGuard(ctx, db, api, "a", media.Server{ClientIdentifier: "s"}, guard, func(progress.Record) bool { return false })
	if _, err := db.Pending(ctx, "active"); err != store.ErrMissing || api.sends != 1 {
		t.Fatalf("finished playback was not recovered: sends=%d err=%v", api.sends, err)
	}
}

func (f *progressFake) PlaybackDetails(context.Context, media.Server, string) (media.PlaybackDetails, error) {
	return f.remote, nil
}
func (f *progressFake) Timeline(_ context.Context, _ media.Server, _, state string, _, _ int64) error {
	f.sends++
	if state != "stopped" {
		return errors.New("wrong state")
	}
	if f.fail {
		return errors.New("unknown delivery")
	}
	return nil
}
func TestRecoveryAvoidsOverwritingRemote(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	r := progress.Record{ID: "one", Scope: "a", Server: "s", Key: "1", State: "playing", Seq: 1, Offset: 100, Duration: 1000, Base: progress.Snapshot{Offset: 10, Count: 1, LastViewed: 1}}
	if _, e = db.Queue(ctx, r); e != nil {
		t.Fatal(e)
	}
	api := &progressFake{remote: media.PlaybackDetails{ViewOffset: 20, ViewCount: 1, LastViewedAt: 1}}
	recoverPending(ctx, db, api, "a", media.Server{ClientIdentifier: "s"})
	pending, e := db.Pending(ctx, "one")
	if e != nil || !pending.Conflict || api.sends != 0 {
		t.Fatal(pending, e, api.sends)
	}
	r.ID = "two"
	if _, e = db.Queue(ctx, r); e != nil {
		t.Fatal(e)
	}
	api.remote.ViewOffset = 10
	recoverPending(ctx, db, api, "a", media.Server{ClientIdentifier: "s"})
	if _, e = db.Pending(ctx, "two"); e != store.ErrMissing || api.sends != 1 {
		t.Fatal(e, api.sends)
	}
	r.ID = "three"
	if _, e = db.Queue(ctx, r); e != nil {
		t.Fatal(e)
	}
	api.fail = true
	recoverPending(ctx, db, api, "a", media.Server{ClientIdentifier: "s"})
	pending, e = db.Pending(ctx, "three")
	if e != nil || !pending.Conflict {
		t.Fatal(pending, e)
	}
}
