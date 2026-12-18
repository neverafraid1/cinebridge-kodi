package main

import (
	"context"
	"errors"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/posters"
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
	p.preload.Store(args[0] != "off")
	p.wakePosters()
	return view{Status: "ok"}
}

type posterSource interface {
	imageSource
	IsPosterPath(string) bool
}

const posterStepInterval = 125 * time.Millisecond

func (p *player) posterLoop(ctx context.Context, s session, api posterSource, servers <-chan media.Server) {
	var srv media.Server
	var paths []string
	var logos []string
	var batch *posters.Batch
	var consecFail int
	// Sleep until a server, completed sync or setting change supplies work.
	var tick <-chan time.Time
	var next time.Time
	var refresh bool
	for {
		select {
		case <-ctx.Done():
			return
		case srv = <-servers:
			refresh = true
		case <-p.posterWake:
			refresh = true
		case <-tick:
		}
		tick = nil
		if !p.preload.Load() || srv.ClientIdentifier != s.LastServer || srv.AccessToken == "" {
			paths = nil
			logos = nil
			batch = nil
			continue
		}
		if p.paused.Load() {
			continue
		}
		if p.waitBackground(ctx) != nil {
			return
		}
		if p.paused.Load() {
			continue
		}
		if wait := time.Until(next); wait > 0 {
			tick = time.After(wait)
			continue
		}
		step := posterStepInterval
		if consecFail > 0 {
			step = time.Second
		}
		next = time.Now().Add(step)
		if batch == nil {
			refresh = false
			consecFail = 0
			src, err := p.db.PosterPaths(ctx, s.Scope, s.LastServer)
			if err != nil {
				continue
			}
			keep := make(map[string]bool, len(src))
			type candidate struct{ id, path string }
			var all []candidate
			for _, path := range src {
				id := imageIDFor(api, s.Scope, s.LastServer, path)
				if id == "" || keep[id] {
					continue
				}
				keep[id] = true
				if api.IsPosterPath(path) {
					all = append(all, candidate{id: id, path: path})
				}
			}
			batch, err = p.posters.BeginFunc(ctx, s.Scope, s.LastServer, func(id string) bool {
				return keep[id] || p.hasActivePoster(s.Scope, s.LastServer, id)
			})
			if err != nil {
				batch = nil
				continue
			}
			paths = paths[:0]
			for _, c := range all {
				if !batch.Have[c.id] {
					paths = append(paths, c.path)
				}
			}
			logos = logos[:0]
			if p.posters.LogoSpace() {
				if logoSrc, lErr := p.db.LogoPaths(ctx, s.Scope, s.LastServer); lErr == nil {
					seenLogo := make(map[string]bool, len(logoSrc))
					for _, lpath := range logoSrc {
						id := imageIDFor(api, s.Scope, s.LastServer, lpath)
						if id == "" || seenLogo[id] {
							continue
						}
						seenLogo[id] = true
						if p.posters.LogoFile(s.Scope, s.LastServer, id) == "" {
							logos = append(logos, lpath)
						}
					}
				}
			}
		}
		if len(logos) > 0 && ctx.Err() == nil {
			if !p.posters.LogoSpace() {
				logos = nil
			} else {
				lpath := logos[0]
				logos = logos[1:]
				id := imageIDFor(api, s.Scope, s.LastServer, lpath)
				if p.posters.LogoFile(s.Scope, s.LastServer, id) != "" {
					consecFail = 0
				} else if err := p.prefetchLogo(ctx, api, srv, s.Scope, lpath); err != nil {
					if errors.Is(err, posters.ErrSpace) || errors.Is(err, media.ErrUnauthorized) {
						logos = nil
					} else if errors.Is(err, media.ErrUnavailable) {
						consecFail++
						if consecFail >= 5 {
							logos = nil
						}
					}
				} else {
					consecFail = 0
				}
			}
		} else if len(paths) > 0 && ctx.Err() == nil {
			if !batch.Space() {
				paths = nil
			} else {
				path := paths[0]
				paths = paths[1:]
				id := imageIDFor(api, s.Scope, s.LastServer, path)
				if p.posters.PosterFile(s.Scope, s.LastServer, id) != "" {
					consecFail = 0
				} else if err := p.savePoster(ctx, api, srv, batch, id, path); err != nil {
					if errors.Is(err, posters.ErrSpace) || errors.Is(err, media.ErrUnauthorized) {
						paths = nil
					} else if errors.Is(err, media.ErrUnavailable) {
						consecFail++
						if consecFail >= 5 {
							paths = nil
						}
					}
				} else {
					consecFail = 0
				}
			}
		}
		if len(paths) == 0 && len(logos) == 0 {
			batch = nil
		}
		if batch != nil || refresh {
			wait := time.Until(next)
			if batch == nil || consecFail > 0 {
				if wait < time.Second {
					wait = time.Second
				}
			} else if wait <= 0 {
				wait = 10 * time.Millisecond
			}
			tick = time.After(wait)
		}
	}
}

func (p *player) prefetchLogo(ctx context.Context, api imageSource, srv media.Server, scope, path string) error {
	select {
	case p.bgSlots <- struct{}{}:
		defer func() { <-p.bgSlots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if warmed := p.warmLogo(ctx, scope, api, srv, path); warmed != "" {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !p.posters.LogoSpace() {
		return posters.ErrSpace
	}
	return nil
}

func (p *player) savePoster(ctx context.Context, api imageSource, srv media.Server, batch *posters.Batch, id, path string) error {
	select {
	case p.bgSlots <- struct{}{}:
		defer func() { <-p.bgSlots }()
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
