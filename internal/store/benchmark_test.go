package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

func BenchmarkPageLargeLibrary(b *testing.B) {
	ctx := context.Background()
	db, err := Open(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	l := List{Scope: "benchmark", Server: "server", Kind: "movie", Key: "1", Section: "1"}
	scan, err := db.Begin(ctx, l)
	if err != nil {
		b.Fatal(err)
	}
	for start := 0; start < 100000; start += 500 {
		items := make([]media.Item, 500)
		for i := range items {
			items[i] = media.Item{RatingKey: fmt.Sprint(start + i + 1), Type: "movie", Title: fmt.Sprintf("Movie %06d", start+i)}
		}
		if err = db.Append(ctx, scan, items); err != nil {
			b.Fatal(err)
		}
	}
	if err = db.Finish(ctx, scan); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err = db.Page(ctx, l, (i*50)%99950, 50); err != nil {
			b.Fatal(err)
		}
	}
}
