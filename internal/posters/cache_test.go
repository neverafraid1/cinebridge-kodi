package posters

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"os"
	"strings"
	"testing"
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
