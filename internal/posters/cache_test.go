package posters

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPosterBounds(t *testing.T) {
	var src bytes.Buffer
	if err := jpeg.Encode(&src, image.NewRGBA(image.Rect(0, 0, 720, 1080)), nil); err != nil {
		t.Fatal(err)
	}
	data, err := thumbnail(&src)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 360 || cfg.Height != 540 {
		t.Fatal(cfg, err)
	}
	if _, err := thumbnail(strings.NewReader("invalid")); err == nil {
		t.Fatal("invalid image accepted")
	}
	// Test ultra-high-res 2400x3600 (8.64MP > old 6MP limit) poster downscaling.
	var hiRes bytes.Buffer
	if err := jpeg.Encode(&hiRes, image.NewGray(image.Rect(0, 0, 2400, 3600)), &jpeg.Options{Quality: 50}); err != nil {
		t.Fatal(err)
	}
	hiThumb, err := thumbnail(&hiRes)
	if err != nil {
		t.Fatalf("expected 2400x3600 poster to thumbnail cleanly, got %v", err)
	}
	if cfg2, e := jpeg.DecodeConfig(bytes.NewReader(hiThumb)); e != nil || cfg2.Width != 360 || cfg2.Height != 540 {
		t.Fatal(cfg2, e)
	}

	b := Batch{dir: t.TempDir(), used: Limit}
	if err := b.Save(context.Background(), strings.Repeat("a", 32), nil); !errors.Is(err, ErrSpace) {
		t.Fatal(err)
	}
}

func TestPosterCleanup(t *testing.T) {
	ctx := context.Background()
	c := New(t.TempDir())
	id := strings.Repeat("a", 32)
	if c.Path("x", "s", strings.Repeat("../", 10)+"xx") != "" {
		t.Fatal("invalid path")
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"a", "s"}, {"a", "t"}, {"b", "s"}} {
		b, err := c.Begin(ctx, pair[0], pair[1], nil)
		if err != nil {
			t.Fatal(err)
		}
		if !b.Space() {
			t.Skip("free space below reserve")
		}
		if err = b.Save(ctx, id, bytes.NewReader(buf.Bytes())); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := c.Begin(ctx, "a", "s", map[string]bool{id: true}); err != nil || b.used != 3*4096 {
		t.Fatal(b, err)
	}
	if b, err := c.Begin(ctx, "a", "s", nil); err != nil || b.used != 2*4096 {
		t.Fatal(b, err)
	}
	if _, err := os.Stat(c.Path("a", "s", id)); !os.IsNotExist(err) {
		t.Fatal("obsolete poster retained")
	}
	if err := c.Clear("a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.Path("a", "t", id)); !os.IsNotExist(err) {
		t.Fatal("logout retained poster")
	}
	if _, err := os.Stat(c.Path("b", "s", id)); err != nil {
		t.Fatal(err)
	}
}

func TestLogoCacheInMemoryTrackingAndLRU(t *testing.T) {
	c := New(t.TempDir())
	c.logoLimit = 8192 // 2 blocks max: 3rd logo forces LRU eviction of oldest
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewNRGBA(image.Rect(0, 0, 16, 16))); err != nil {
		t.Fatal(err)
	}
	raw := pngBuf.Bytes()
	id1 := strings.Repeat("1", 32)
	id2 := strings.Repeat("2", 32)
	id3 := strings.Repeat("3", 32)

	p1, err := c.SaveLogo("a", "s", id1, raw)
	if err != nil || !strings.HasSuffix(p1, ".png") {
		t.Fatal(p1, err)
	}
	p2, err := c.SaveLogo("a", "s", id2, raw)
	if err != nil {
		t.Fatal(p2, err)
	}
	// Make id1 clearly older than id2 so LRU evicts id1 first and preserves id2.
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(p1, old, old); err != nil {
		t.Fatal(err)
	}

	p3, err := c.SaveLogo("a", "s", id3, raw)
	if err != nil || p3 == "" {
		t.Fatal("expected SaveLogo to evict and succeed:", p3, err)
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Fatalf("oldest logo %s was not evicted by LRU", p1)
	}
	if _, err := os.Stat(p2); err != nil {
		t.Fatalf("newer logo %s should have been retained: %v", p2, err)
	}
	if _, err := os.Stat(p3); err != nil {
		t.Fatalf("newly saved logo missing: %v", err)
	}
	if c.logoUsed != 8192 {
		t.Fatalf("unexpected tracked logoUsed=%d want 8192", c.logoUsed)
	}
}

func TestPosterFileInMemoryIndexAndOpportunisticSave(t *testing.T) {
	c := New(t.TempDir())
	c.posterLimit = 8192
	var src bytes.Buffer
	if err := jpeg.Encode(&src, image.NewRGBA(image.Rect(0, 0, 120, 180)), nil); err != nil {
		t.Fatal(err)
	}
	raw := src.Bytes()
	id1 := strings.Repeat("a", 32)
	id2 := strings.Repeat("b", 32)
	id3 := strings.Repeat("c", 32)

	if got := c.PosterFile("a", "s", id1); got != "" {
		t.Fatalf("expected uncached poster to return empty, got %q", got)
	}
	p1, err := c.SavePoster("a", "s", id1, raw)
	if err != nil || p1 == "" {
		t.Fatal("SavePoster id1:", p1, err)
	}
	if got := c.PosterFile("a", "s", id1); got != p1 {
		t.Fatalf("PosterFile id1=%q want %q", got, p1)
	}
	p2, err := c.SavePoster("a", "s", id2, raw)
	if err != nil || p2 == "" {
		t.Fatal("SavePoster id2:", err)
	}
	// Make id1 older than id2 so SavePoster LRU evicts id1 and retains id2.
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(p1, old, old); err != nil {
		t.Fatal(err)
	}
	p3, err := c.SavePoster("a", "s", id3, raw)
	if err != nil || p3 == "" {
		t.Fatalf("expected SavePoster LRU eviction to succeed, got %v", err)
	}
	if got := c.PosterFile("a", "s", id1); got != "" {
		t.Fatalf("oldest poster id1 should have been evicted by LRU, got %q", got)
	}
	if got := c.PosterFile("a", "s", id2); got != p2 {
		t.Fatalf("newer poster id2 should have been retained, got %q", got)
	}
	if got := c.PosterFile("a", "s", id3); got != p3 {
		t.Fatalf("new poster id3 missing, got %q", got)
	}
	// Begin with keep={id2} should evict id3 from both disk and in-memory posterFiles.
	if _, err := c.Begin(context.Background(), "a", "s", map[string]bool{id2: true}); err != nil {
		t.Fatal(err)
	}
	if got := c.PosterFile("a", "s", id3); got != "" {
		t.Fatalf("evicted poster id3 still returned by PosterFile: %q", got)
	}
	if got := c.PosterFile("a", "s", id2); got == "" {
		t.Fatal("retained poster id2 missing from PosterFile")
	}
	// When posterLimit is smaller than a single block, SavePoster returns ErrSpace.
	c.posterLimit = 1024
	if _, err := c.SavePoster("a", "s", id1, raw); !errors.Is(err, ErrSpace) {
		t.Fatalf("expected ErrSpace below 1-block limit, got %v", err)
	}
}
