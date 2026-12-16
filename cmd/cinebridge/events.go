package main

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
)

// A single listener and a single catalogue writer per selected server.
// Bursts occupy one wakeup plus one flag per library, even during a scan.
type notifications struct {
	mu        sync.Mutex
	wake      chan struct{}
	dirty     map[string]bool
	server    media.Server
	cancel    context.CancelFunc
	done      chan struct{}
	connected bool
}

func (n *notifications) add(ev media.LibraryEvent) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.dirty == nil {
		n.dirty = make(map[string]bool)
	}
	if _, known := n.dirty[ev.Section]; !known && len(n.dirty) >= 256 {
		ev.Section = ""
	}
	n.dirty[ev.Section] = n.dirty[ev.Section] || ev.Deleted
	select {
	case n.wake <- struct{}{}:
	default:
	}
}
func (n *notifications) take() map[string]bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	select {
	case <-n.wake:
	default:
	}
	rows := n.dirty
	n.dirty = nil
	return rows
}
func (n *notifications) stop() {
	if n.cancel != nil {
		n.cancel()
		<-n.done
		n.cancel = nil
	}
}
func (n *notifications) follow(parent context.Context, api media.Watcher, srv media.Server, selected store.Selection) {
	if n.cancel != nil && reflect.DeepEqual(n.server, srv) {
		return
	}
	n.stop()
	if selected != nil && len(selected) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	n.cancel = cancel
	n.done = make(chan struct{})
	n.server = srv
	go func() {
		defer close(n.done)
		delay := 2 * time.Second
		retry := false
		for ctx.Err() == nil {
			started := time.Now()
			watchErr := api.Watch(ctx, srv, func() {
				n.mu.Lock()
				n.connected = true
				n.mu.Unlock()
				if retry {
					n.add(media.LibraryEvent{})
				}
			}, func(ev media.LibraryEvent) {
				if ev.Section == "" || selected.Includes(ev.Section) {
					n.add(ev)
				}
			})
			n.mu.Lock()
			n.connected = false
			n.mu.Unlock()
			if ctx.Err() != nil || errors.Is(watchErr, media.ErrUnauthorized) {
				return
			}
			if time.Since(started) > time.Minute {
				delay = 2 * time.Second
			}
			retry = true
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = min(2*delay, 2*time.Minute)
		}
	}()
}

// The periodic deadline cannot be postponed by a stream of notifications.
func (n *notifications) wait(ctx context.Context, deadline time.Time) (map[string]bool, bool) {
	periodic := time.NewTimer(time.Until(deadline))
	defer periodic.Stop()
	select {
	case <-ctx.Done():
		return nil, false
	case <-periodic.C:
		return nil, true
	case <-n.wake:
	}
	// If the periodic timer wins, preserve pending deletion hints for the next pass.
	select {
	case <-ctx.Done():
		return nil, false
	case <-periodic.C:
		select {
		case n.wake <- struct{}{}:
		default:
		}
		return nil, true
	case <-time.After(5 * time.Second):
		return n.take(), true
	}
}
