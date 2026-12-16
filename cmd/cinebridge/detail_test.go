package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

type pngLogoSource struct {
	data  []byte
	calls int
}

func (f *pngLogoSource) OpenImage(context.Context, media.Server, string, string) (*http.Response, error) {
	f.calls++
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": []string{"image/png"}},
		Body:       io.NopCloser(bytes.NewReader(f.data)),
	}, nil
}
func (f *pngLogoSource) ValidImagePath(p string) bool { return strings.HasPrefix(p, "/") }

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestWarmLogoSavesTypedFileAndUpgradesLegacy(t *testing.T) {
	dir := t.TempDir()
	p, err := newPlayer(nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()

	raw := tinyPNG(t)
	src := &pngLogoSource{data: raw}
	srv := media.Server{ClientIdentifier: "srv1"}
	path := "/library/metadata/132714/clearLogo/1"

	// 1. Cold warm downloads once and saves as .png.
	local := p.warmLogo(context.Background(), "scopeA", src, srv, path)
	if local == "" || !strings.HasSuffix(local, ".png") {
		t.Fatalf("expected .png local path, got %q", local)
	}
	if src.calls != 1 {
		t.Fatalf("expected 1 fetch, got %d", src.calls)
	}
	// 2. Second warm + logoURL hit disk directly without fetching again.
	if again := p.warmLogo(context.Background(), "scopeA", src, srv, path); again != local {
		t.Fatalf("expected cached path %q, got %q", local, again)
	}
	if got := p.logoURL("scopeA", src, srv, path); got != local {
		t.Fatalf("logoURL expected local path %q, got %q", local, got)
	}
	if src.calls != 1 {
		t.Fatalf("expected disk cache hit with 0 extra fetches, got %d", src.calls)
	}

	// 3. Legacy .img upgrades in-place to .png without network I/O.
	path2 := "/library/metadata/999/clearLogo/2"
	id2 := imageIDFor(src, "scopeA", srv.ClientIdentifier, path2)
	legacy := p.posters.LogoPath("scopeA", srv.ClientIdentifier, id2)
	if err := os.MkdirAll(filepath.Dir(legacy), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, raw, 0600); err != nil {
		t.Fatal(err)
	}
	upgraded := p.warmLogo(context.Background(), "scopeA", src, srv, path2)
	if !strings.HasSuffix(upgraded, ".png") || src.calls != 1 {
		t.Fatalf("legacy upgrade failed: path=%q calls=%d", upgraded, src.calls)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("expected legacy .img to be cleaned up, stat err=%v", err)
	}
}

func TestSelectSeasonAndEpisodeIndex(t *testing.T) {
	zero, one, two := 0, 1, 2
	f5, f10 := media.FlexInt(5), media.FlexInt(10)
	seasons := []media.Item{
		{RatingKey: "s0", Index: &zero, LeafCount: &f5, ViewedLeafCount: &f5},
		{RatingKey: "s1", Index: &one, LeafCount: &f10, ViewedLeafCount: &f10},
		{RatingKey: "s2", Index: &two, LeafCount: &f10, ViewedLeafCount: &f5},
	}
	if idx := selectSeasonIndex(seasons, "", ""); idx != 2 {
		t.Fatalf("expected first unwatched non-special season (2), got %d", idx)
	}
	if idx := selectSeasonIndex(seasons, "s1", ""); idx != 1 {
		t.Fatalf("expected focusKey season (1), got %d", idx)
	}

	episodes := []media.Item{
		{RatingKey: "e1", ViewCount: 1},
		{RatingKey: "e2", ViewCount: 0},
		{RatingKey: "e3", ViewOffset: 42000},
	}
	if idx := selectEpisodeIndex(episodes, "", ""); idx != 2 {
		t.Fatalf("expected in-progress episode (2), got %d", idx)
	}
	if idx := selectEpisodeIndex(episodes, "", "e2"); idx != 1 {
		t.Fatalf("expected target episode (1), got %d", idx)
	}
}

func TestLocalLogoFileOnlyReturnsDiskPath(t *testing.T) {
	dir := t.TempDir()
	p, err := newPlayer(nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	src := &pngLogoSource{data: tinyPNG(t)}
	srv := media.Server{ClientIdentifier: "srv1"}
	path := "/library/metadata/100/clearLogo/1"

	// Before warming to disk, localLogoFile must return "" (never an HTTP URL).
	if got := p.localLogoFile("scopeA", src, srv, path); got != "" {
		t.Fatalf("expected empty localLogoFile before warm, got %q", got)
	}
	if src.calls != 0 {
		t.Fatalf("localLogoFile must never hit network, calls=%d", src.calls)
	}
	warmed := p.warmLogo(context.Background(), "scopeA", src, srv, path)
	if warmed == "" {
		t.Fatal("warmLogo failed")
	}
	if got := p.localLogoFile("scopeA", src, srv, path); got != warmed {
		t.Fatalf("expected disk path %q, got %q", warmed, got)
	}
}
