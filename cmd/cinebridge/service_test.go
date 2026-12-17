package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
)

func TestServiceLifecycle(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, dir) }()
	path := filepath.Join(dir, "service.sock")
	deadline := time.Now().Add(3 * time.Second)
	var c net.Conn
	for time.Now().Before(deadline) {
		var e error
		c, e = net.Dial("unix", path)
		if e == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c == nil {
		t.Fatal("service did not start")
	}
	if mode, err := os.Stat(path); err != nil || mode.Mode().Perm() != 0600 {
		t.Fatal(mode, err)
	}
	if err := serve(context.Background(), dir); err == nil {
		t.Fatal("second server acquired lock")
	}
	if err := json.NewEncoder(c).Encode(serviceRequest{Action: "home"}); err != nil {
		t.Fatal(err)
	}
	var v view
	if err := json.NewDecoder(c).Decode(&v); err != nil || v.Status != "login" {
		t.Fatal(v, err)
	}
	c.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown hung")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("socket remains", err)
	}
}

func TestLongProfileSocket(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("a", 70), strings.Repeat("b", 70))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := serviceSocketPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(path) > 100 || path == filepath.Join(dir, "service.sock") {
		t.Fatal("invalid fallback path")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, dir) }()
	deadline := time.Now().Add(3 * time.Second)
	var c net.Conn
	for time.Now().Before(deadline) {
		var e error
		c, e = net.Dial("unix", path)
		if e == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c == nil {
		cancel()
		t.Fatal("long-path service did not start")
	}
	c.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("service shutdown hung")
	}
}

func TestStartupStateAndInitialSyncReadiness(t *testing.T) {
	prep := newStartupState()
	prep.update(store.Progress{Stage: "schema", Percent: 5})
	prep.update(store.Progress{Stage: "item_index", Percent: 50, Done: 1, Total: 2})
	r1 := prep.reply()
	if r1["status"] != "preparing" || r1["phase"] != "db_migrate" || r1["percent"].(int) < 20 {
		t.Fatalf("unexpected item_index reply: %+v", r1)
	}
	prep.update(store.Progress{Stage: "credit_index", Percent: 50, Done: 100, Total: 200})
	r2 := prep.reply()
	if r2["percent"].(int) <= r1["percent"].(int) || r2["percent"].(int) >= 100 {
		t.Fatalf("expected monotonic credit_index percent, got %v -> %v", r1["percent"], r2["percent"])
	}

	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := save(filepath.Join(dir, "session.json"), session{Token: "tok", Scope: "u", LastServer: "srv", ClientID: "cid"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLibraries(ctx, "u", "srv", "NAS", []media.Section{{Key: "1", Type: "movie", Title: "Movies"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSelection(ctx, "u", "srv", nil); err != nil {
		t.Fatal(err)
	}
	mgr := &syncManager{db: db, state: "running", percent: 42, section: "Movies", items: 120}
	r := mgr.readiness(ctx, dir)
	if r["status"] != "preparing" || r["phase"] != "initial_sync" || r["percent"] != 42 || r["section"] != "Movies" {
		t.Fatalf("expected initial_sync preparing, got %+v", r)
	}
	if err := db.FinishSection(ctx, "u", "srv", "1", "m1", []store.ListKey{{Kind: "movie", Key: "1"}}, 100); err != nil {
		t.Fatal(err)
	}
	r = mgr.readiness(ctx, dir)
	if r["status"] != "ready" {
		t.Fatalf("expected ready after initial sync finishes, got %+v", r)
	}
}

func TestShelfDirectPosterLettersNoCreditsAndHomeShelves(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	s := session{Token: "tok", Scope: "u", LastServer: "srv", ClientID: "cid"}
	if err := save(filepath.Join(dir, "session.json"), s); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveLibraries(ctx, "u", "srv", "NAS", []media.Section{{Key: "1", Type: "movie", Title: "Movies"}}); err != nil {
		t.Fatal(err)
	}
	ml := store.List{Scope: "u", Server: "srv", Section: "1", Kind: "movie", Key: "1"}
	sc, err := db.Begin(ctx, ml)
	if err != nil {
		t.Fatal(err)
	}
	thumbPath := "/library/metadata/10/thumb/1"
	if err := db.Append(ctx, sc, []media.Item{{
		RatingKey: "10", Type: "movie", Title: "Avatar", TitleSort: "avatar",
		Year: 2009, AudienceRating: 8.4, Thumb: thumbPath, Art: "/library/metadata/10/art/1",
		Duration: 10000, ViewOffset: 3000,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(ctx, sc); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishSection(ctx, "u", "srv", "1", "m1", []store.ListKey{{Kind: "movie", Key: "1"}}, 100); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveCredits(ctx, "u", "srv", []media.Item{{
		RatingKey: "10", Type: "movie", UpdatedAt: 1,
		Role: []media.Person{{Tag: "Sam Worthington", Thumb: "/library/people/1/thumb/1"}},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Pre-populate a cached local poster file and verify shelf returns its direct disk path.
	pTmp, err := newPlayer(nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	var jpgBuf bytes.Buffer
	_ = jpeg.Encode(&jpgBuf, image.NewRGBA(image.Rect(0, 0, 60, 90)), nil)
	pid := imageID("u", "srv", thumbPath)
	wantLocalPoster, err := pTmp.posters.SavePoster("u", "srv", pid, jpgBuf.Bytes())
	pTmp.close()
	if err != nil || wantLocalPoster == "" {
		t.Fatal("SavePoster:", wantLocalPoster, err)
	}

	done := make(chan error, 1)
	go func() { done <- serve(ctx, dir) }()
	sock := filepath.Join(dir, "service.sock")
	var c net.Conn
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if c, err = net.Dial("unix", sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c == nil {
		t.Fatal("service did not start")
	}
	c.Close()

	call := func(action string, args ...string) map[string]any {
		conn, e := net.Dial("unix", sock)
		if e != nil {
			t.Fatal(e)
		}
		defer conn.Close()
		if e := json.NewEncoder(conn).Encode(serviceRequest{Action: action, Args: args}); e != nil {
			t.Fatal(e)
		}
		var out map[string]any
		if e := json.NewDecoder(conn).Decode(&out); e != nil {
			t.Fatal(e)
		}
		return out
	}

	// Wait until async DB open completes.
	for i := 0; i < 100; i++ {
		if r := call("ready_status"); r["status"] != "preparing" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	shelf := call("shelf", "srv", "movie", "1", "0", "42", "", "", "", "")
	if shelf["status"] != "page" {
		t.Fatalf("unexpected shelf reply: %+v", shelf)
	}
	page := shelf["page"].(map[string]any)
	if page["hasLetters"] != true || len(page["letters"].([]any)) != 1 {
		t.Fatalf("expected bundled letters on shelf page: %+v", page)
	}
	first := page["items"].([]any)[0].(map[string]any)
	if first["thumb"] != wantLocalPoster {
		t.Fatalf("expected direct local poster path %q, got %v", wantLocalPoster, first["thumb"])
	}
	if first["progress"] != float64(30) {
		t.Fatalf("expected progress=30, got %v", first["progress"])
	}
	if _, hasRole := first["Role"]; hasRole {
		t.Fatalf("shelf card must not attach cast Role credits: %+v", first)
	}

	cancel()
	<-done
}

func TestReadinessWaitWakesImmediatelyOnStateBroadcast(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := db.SaveLibraries(ctx, "u", "srv", "NAS", []media.Section{{Key: "1", Title: "Movies", Type: "movie"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSelection(ctx, "u", "srv", nil); err != nil {
		t.Fatal(err)
	}
	if err := save(filepath.Join(dir, "session.json"), session{
		Provider:   "plex",
		Token:      "tok",
		ClientID:   "cid",
		Scope:      "u",
		LastServer: "srv",
	}); err != nil {
		t.Fatal(err)
	}

	mgr := &syncManager{db: db, state: "running", percent: 10, section: "Movies"}
	initial := mgr.readiness(ctx, dir)
	if initial["status"] != "preparing" {
		t.Fatalf("expected preparing, got %+v", initial)
	}
	seq, _ := initial["seq"].(string)
	if seq == "" {
		t.Fatalf("expected non-empty seq in %+v", initial)
	}

	start := time.Now()
	go func() {
		time.Sleep(15 * time.Millisecond)
		mgr.mu.Lock()
		mgr.percent = 55
		mgr.items = 120
		mgr.notifyReadyLocked()
		mgr.mu.Unlock()
	}()
	next := mgr.readinessWait(ctx, dir, []string{"wait", seq})
	elapsed := time.Since(start)
	if elapsed >= 150*time.Millisecond {
		t.Fatalf("expected instant wakeup (<150ms), took %v", elapsed)
	}
	if next["percent"] != 55 || next["items"] != 120 {
		t.Fatalf("expected updated progress 55%%/120 items, got %+v", next)
	}
}
