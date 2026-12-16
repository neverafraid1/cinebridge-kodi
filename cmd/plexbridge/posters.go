package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/neverafraid1/plexbridge-kodi/internal/plex"
	"github.com/neverafraid1/plexbridge-kodi/internal/posters"
)

func (p *player) wakePosters() {
	select {
	case p.posterWake <- struct{}{}:
	default:
	}
}
func (p *player) posterMode(args []string) view {
	if len(args) != 1 || (args[0] != "on" && args[0] != "off" && args[0] != "pause") {
		return view{Status: "invalid"}
	}
	p.paused.Store(args[0] == "pause")
	if !p.preload.Swap(args[0] != "off") && args[0] != "off" {
		p.wakePosters()
	}
	return view{Status: "ok"}
}

func (p *player) posterLoop(ctx context.Context, s session, api imageSource, servers <-chan plex.Server) {
	var srv plex.Server
	var paths []string
	var batch *posters.Batch
	var retry time.Time
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case updated := <-servers:
			srv = updated
			if srv.ClientIdentifier == "" {
				paths = nil
				batch = nil
			}
			continue
		case <-p.posterWake:
			retry = time.Time{}
			continue
		case <-timer.C:
		}
		timer.Reset(time.Second)
		if !p.preload.Load() {
			paths = nil
			batch = nil
			retry = time.Time{}
			continue
		}
		if srv.ClientIdentifier != s.LastServer || srv.AccessToken == "" || p.paused.Load() || time.Now().Before(retry) {
			continue
		}
		if batch == nil {
			src, err := p.db.PosterPaths(ctx, s.Scope, s.LastServer)
			if err != nil {
				retry = time.Now().Add(5 * time.Second)
				continue
			}
			keep := make(map[string]bool, len(src))
			paths = nil
			for _, path := range src {
				if !strings.HasPrefix(path, "/library/metadata/") || !strings.Contains(path, "/thumb/") {
					continue
				}
				if id := imageID(s.Scope, s.LastServer, path); id != "" && !keep[id] {
					keep[id] = true
					paths = append(paths, path)
				}
			}
			batch, err = p.posters.Begin(ctx, s.Scope, s.LastServer, keep)
			if err != nil {
				batch = nil
				retry = time.Now().Add(time.Minute)
				continue
			}
		}
		// Skip local hits in small bursts, then download at most one poster.
		for i := 0; i < 128 && len(paths) > 0 && ctx.Err() == nil; i++ {
			path := paths[0]
			id := imageID(s.Scope, s.LastServer, path)
			if info, e := os.Stat(p.posters.Path(s.Scope, s.LastServer, id)); e == nil && info.Size() > 0 {
				paths = paths[1:]
				continue
			}
			if !batch.Space() {
				retry = time.Now().Add(15 * time.Minute)
				batch = nil
				break
			}
			paths = paths[1:]
			if e := p.savePoster(ctx, api, srv, batch, id, path); e != nil {
				if errors.Is(e, posters.ErrSpace) {
					batch = nil
					retry = time.Now().Add(15 * time.Minute)
				} else {
					retry = time.Now().Add(5 * time.Second)
				}
			}
			break
		}
		if len(paths) == 0 {
			batch = nil
			retry = time.Now().Add(15 * time.Minute)
		}
	}
}

func (p *player) savePoster(ctx context.Context, api imageSource, srv plex.Server, batch *posters.Batch, id, path string) error {
	select {
	case p.imageSlots <- struct{}{}:
		defer func() { <-p.imageSlots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := api.OpenImage(ctx, srv, path, "GET")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return batch.Save(ctx, id, res.Body)
}
