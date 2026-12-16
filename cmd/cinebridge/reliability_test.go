package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/progress"
)

func TestDiscoveryIsolation(t *testing.T) {
	var c discovery
	calls := 0
	load := func(scope string, force bool) int {
		rows, e := c.load(context.Background(), scope, force, func() ([]media.Server, error) { calls++; return []media.Server{{ClientIdentifier: scope}}, nil })
		if e != nil || rows[0].ClientIdentifier != scope {
			t.Fatal("wrong account")
		}
		return calls
	}
	if load("a", false) != 1 || load("a", false) != 1 || load("b", false) != 2 || load("b", true) != 3 {
		t.Fatal("unexpected discovery reuse")
	}
	c.until = time.Now().Add(-time.Second)
	if load("b", false) != 4 {
		t.Fatal("expired discovery reused")
	}
	c.clear()
	if load("b", false) != 5 {
		t.Fatal("discovery survived logout")
	}
}

func TestRecoverDamagedSession(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if browse(ctx, dir, "home", nil).Status != "corrupt_session" || browse(ctx, dir, "reset_session", nil).Status != "login" {
		t.Fatal("recovery failed")
	}
	s, e := readSession(dir)
	if e != nil || s.ClientID == "" || s.Token != "" {
		t.Fatal("bad recovery")
	}
	s.Token = "test"
	s.Scope = "other"
	if err := save(path, s); err != nil {
		t.Fatal(err)
	}
	browse(ctx, dir, "reset_session", nil)
	if got, e := readSession(dir); e != nil || got != s {
		t.Fatal("stale reset erased a valid login")
	}
}

func TestProgressDecisionExpires(t *testing.T) {
	r := progress.Record{ID: "first", Seq: 1, Offset: 30}
	remote := media.PlaybackDetails{ViewOffset: 40}
	revision := comparisonID(r, remote)
	remote.ViewCount++
	if comparisonID(r, remote) == revision {
		t.Fatal("remote watch change ignored")
	}
	remote.ViewCount--
	r.Seq++
	if comparisonID(r, remote) == revision {
		t.Fatal("new local event ignored")
	}
}

func TestImageEviction(t *testing.T) {
	p, e := newPlayer(nil, "")
	if e != nil {
		t.Fatal(e)
	}
	defer p.close()
	image := func(i int) string {
		return p.image("scope", &proxyFake{}, media.Server{ClientIdentifier: "s"}, fmt.Sprintf("/library/metadata/%d/thumb/1", i))
	}
	first, second := image(1), image(2)
	for i := 3; i <= 20000; i++ {
		image(i)
	}
	if image(1) != first || image(20001) == "" || image(1) != first {
		t.Fatal("unexpected image eviction")
	}
	if _, exists := p.images[second[len(second)-32:]]; exists || image(2) != second {
		t.Fatal("old entry retained or ID changed")
	}
	if len(p.images) != 20000 || p.order.Len() != 20000 {
		t.Fatal("unbounded image cache")
	}
}
