package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/progress"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
)

type serviceRequest struct {
	Action string   `json:"action"`
	Args   []string `json:"args"`
}

type startupState struct {
	mu      sync.Mutex
	stage   string
	percent int
	done    int
	total   int
	sawItem bool
	seq     uint64
	changed chan struct{}
	err     error
	readyCh chan struct{}
}

func newStartupState() *startupState {
	return &startupState{
		stage:   "schema",
		changed: make(chan struct{}),
		readyCh: make(chan struct{}),
	}
}

func (s *startupState) update(p store.Progress) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pct := s.percent
	switch p.Stage {
	case "schema":
		if pct < 5 {
			pct = 5
		}
	case "item_index":
		s.sawItem = true
		mapped := 5 + (p.Percent*40)/100
		if mapped > pct {
			pct = mapped
		}
	case "credit_index":
		base, span := 5, 94
		if s.sawItem {
			base, span = 45, 54
		}
		mapped := base + (p.Percent*span)/100
		if mapped > 99 {
			mapped = 99
		}
		if mapped > pct {
			pct = mapped
		}
	}
	if s.stage != p.Stage || s.percent != pct || s.done != p.Done || s.total != p.Total {
		s.stage = p.Stage
		s.percent = pct
		s.done = p.Done
		s.total = p.Total
		s.seq++
		close(s.changed)
		s.changed = make(chan struct{})
	}
}

func (s *startupState) snapshot() (map[string]any, string, chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seq := fmt.Sprintf("prep:%d", s.seq)
	return map[string]any{
		"status":  "preparing",
		"phase":   "db_migrate",
		"stage":   s.stage,
		"percent": s.percent,
		"done":    s.done,
		"total":   s.total,
		"seq":     seq,
	}, seq, s.changed
}

func (s *startupState) reply() map[string]any {
	rep, _, _ := s.snapshot()
	return rep
}

func applyAdaptiveMemoryLimit() {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	if store.SystemMemoryBytes() > 2<<30 {
		debug.SetMemoryLimit(144 << 20)
	} else {
		debug.SetMemoryLimit(80 << 20)
	}
}

// A lock prevents a second service from removing a live service's socket.
func serve(ctx context.Context, dir string) error {
	applyAdaptiveMemoryLimit()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "service.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	path, err := serviceSocketPath(dir)
	if err != nil {
		return err
	}
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer listener.Close()
	defer os.Remove(path)
	if err = os.Chmod(path, 0600); err != nil {
		return err
	}
	go func() { <-ctx.Done(); listener.Close() }()

	prep := newStartupState()
	prio := newPriorityGate(1500 * time.Millisecond)
	var (
		db      *store.Store
		player  *player
		cache   = discovery{parent: ctx}
		manager *syncManager
	)
	go func() {
		defer close(prep.readyCh)
		openedDB, openErr := store.OpenWithProgress(dir, prep.update)
		if openErr != nil {
			prep.err = openErr
			listener.Close()
			return
		}
		if bfErr := openedDB.BackfillCreditNamesWithProgress(ctx, prep.update); bfErr != nil {
			openedDB.Close()
			prep.err = bfErr
			listener.Close()
			return
		}
		openedDB.SetBackgroundYield(prio.waitBackground)
		openedPlayer, plErr := newPlayer(openedDB, dir)
		if plErr != nil {
			openedDB.Close()
			prep.err = plErr
			listener.Close()
			return
		}
		openedPlayer.prio = prio
		openedPlayer.discovery = &cache
		openedManager := &syncManager{
			player:     openedPlayer,
			prio:       prio,
			db:         openedDB,
			progressMu: &openedPlayer.locks,
			active: func(record progress.Record) bool {
				return openedPlayer.playingItem(record.Scope, record.Server, record.Key)
			},
		}
		// Migrate pre-scope sessions before accepting concurrent readers.
		if old, e := readSession(dir); e == nil && old.Token != "" && old.ClientID != "" && old.Scope == "" {
			scopeID, idErr := randomID()
			if idErr != nil {
				openedPlayer.close()
				openedDB.Close()
				prep.err = idErr
				listener.Close()
				return
			}
			old.Scope = scopeID
			if saveErr := save(filepath.Join(dir, "session.json"), old); saveErr != nil {
				openedPlayer.close()
				openedDB.Close()
				prep.err = saveErr
				listener.Close()
				return
			}
		}
		if current, e := readSession(dir); e == nil {
			openedManager.start(ctx, current)
		}
		db = openedDB
		player = openedPlayer
		manager = openedManager
	}()
	defer func() {
		<-prep.readyCh
		if manager != nil {
			manager.stop()
		}
		resetProviders()
		cache.clear()
		if player != nil {
			player.close()
		}
		if db != nil {
			db.Close()
		}
	}()

	registry := sessions{parent: ctx}
	var linking sync.Mutex
	limits := newLimits()
	sockets := make(chan struct{}, 24)
	var clients sync.WaitGroup
	defer clients.Wait()
	for {
		conn, e := listener.Accept()
		if e != nil {
			<-prep.readyCh
			if ctx.Err() != nil {
				return nil
			}
			if prep.err != nil {
				return prep.err
			}
			return e
		}
		select {
		case sockets <- struct{}{}:
		case <-ctx.Done():
			conn.Close()
			return nil
		}
		clients.Add(1)
		go func() {
			defer clients.Done()
			defer func() { <-sockets }()
			defer conn.Close()
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			br := bufio.NewReaderSize(io.LimitReader(conn, 8192), 8192)
			line, err := br.ReadBytes('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return
			}
			var request serviceRequest
			if len(line) == 0 || json.Unmarshal(line, &request) != nil {
				return
			}
			conn.SetReadDeadline(time.Time{})
			// While database migration/indexing is running, answer immediately with
			// live progress so the client shows a progress dialog instead of timing out.
			select {
			case <-prep.readyCh:
			default:
				if request.Action == "ready_status" && len(request.Args) >= 2 && request.Args[0] == "wait" {
					_, seq, ch := prep.snapshot()
					if request.Args[1] == seq {
						timer := time.NewTimer(300 * time.Millisecond)
						select {
						case <-prep.readyCh:
						case <-ch:
						case <-timer.C:
						case <-ctx.Done():
							timer.Stop()
							return
						}
						timer.Stop()
					}
				} else if request.Action != "ready_status" {
					timer := time.NewTimer(200 * time.Millisecond)
					select {
					case <-prep.readyCh:
					case <-timer.C:
					case <-ctx.Done():
						timer.Stop()
						return
					}
					timer.Stop()
				}
				select {
				case <-prep.readyCh:
				default:
					conn.SetWriteDeadline(time.Now().Add(time.Second))
					json.NewEncoder(conn).Encode(prep.reply())
					return
				}
			}
			if prep.err != nil || db == nil {
				return
			}
			admitTimeout := 250 * time.Millisecond
			if request.Action == "play_event" {
				admitTimeout = 2 * time.Second
			}
			release := limits.admitWait(ctx, request.Action, admitTimeout)
			if release == nil {
				conn.SetWriteDeadline(time.Now().Add(time.Second))
				json.NewEncoder(conn).Encode(view{Status: "overloaded"})
				return
			}
			defer release()
			if isForegroundAction(request.Action) {
				defer prio.enterForeground()()
			}
			requestCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			go func() { _, _ = br.ReadByte(); cancel() }()
			conn.SetWriteDeadline(time.Now().Add(90 * time.Second))
			if request.Action == "link" {
				conn.SetWriteDeadline(time.Time{})
			}
			if requestCtx.Err() != nil {
				return
			}
			enc := json.NewEncoder(conn)
			g := registry.begin()
			stop := context.AfterFunc(g.ctx, func() { cancel(); conn.Close() })
			registered := true
			defer func() {
				if registered {
					stop()
					g.active.Done()
				}
			}()
			if requestCtx.Err() != nil {
				return
			}
			// Probe a candidate with the old account still usable. Only the local
			// commit below retires that account's in-flight work.
			if request.Action == "select" || request.Action == "logout" || request.Action == "reset_session" {
				previous, prevErr := readSession(dir)
				if request.Action == "select" && prevErr != nil && !errors.Is(prevErr, os.ErrNotExist) {
					enc.Encode(view{Status: "storage_error"})
					return
				}
				var v view
				if request.Action == "select" {
					v = browseWithStore(requestCtx, dir, request.Action, request.Args, db, &cache)
					if current, e := readSession(dir); e == nil && current.Scope != "" {
						previous = current
					}
					if v.Status == "sections" && db.SaveLibraries(requestCtx, previous.Scope, v.Server, v.Name, v.Sections) != nil {
						enc.Encode(view{Status: "storage_error"})
						return
					}
					if v.Status != "sections" || v.Server == previous.LastServer {
						if v.Status == "sections" {
							manager.ensure(ctx, requestCtx, previous, &v)
						}
						enc.Encode(v)
						return
					}
				}
				registered = false
				stopped := stop()
				g.active.Done()
				if !stopped || requestCtx.Err() != nil {
					return
				}
				result := registry.change(g, func() view {
					if request.Action == "select" {
						current := previous
						current.LastServer = v.Server
						if !manager.initialize(ctx, current, &v, true) || save(filepath.Join(dir, "session.json"), current) != nil {
							return view{Status: "storage_error"}
						}
					} else {
						var readErr error
						previous, readErr = readSession(dir)
						if request.Action == "logout" && readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
							return view{Status: "storage_error"}
						}
						v = browseWithStore(ctx, dir, request.Action, request.Args, db, &cache)
						if v.Status != "login" {
							return v
						}
					}
					manager.stop()
					player.clear()
					player.clearImages()
					if request.Action != "select" {
						cache.clear()
						resetProviders()
					}
					if request.Action == "logout" && previous.Scope != "" {
						if errors.Join(db.ClearScope(ctx, previous.Scope), player.posters.Clear(previous.Scope)) != nil {
							return view{Status: "storage_error"}
						}
					}
					if v.Status == "sections" {
						previous.LastServer = v.Server
						manager.start(ctx, previous)
					}
					return v
				})
				enc.Encode(result)
				return
			}
			switch request.Action {
			case "play_prepare", "play_abort", "play_options", "item_details", "detail_bundle", "detail_local", "detail_enrich", "play_event",
				"watch_mark", "rating_set":
				reply := player.command(requestCtx, dir, request)
				if m, ok := reply.(map[string]any); ok && (m["status"] == "reauth" || m["status"] == "unavailable") {
					cache.clear()
				}
				enc.Encode(reply)
				return
			case "avatar":
				s, err := readSession(dir)
				if errors.Is(err, os.ErrNotExist) || (err == nil && s.Token == "") {
					enc.Encode(view{Status: "login"})
					return
				}
				if err != nil {
					enc.Encode(view{Status: "storage_error"})
					return
				}
				if len(request.Args) != 1 || request.Args[0] != s.LastServer {
					enc.Encode(view{Status: "invalid"})
					return
				}
				prov, srv, srvErr := player.selectedServer(requestCtx, s, s.LastServer)
				if srvErr != nil {
					if errors.Is(srvErr, media.ErrUnauthorized) {
						cache.clear()
						enc.Encode(view{Status: "reauth"})
						return
					}
					var pErr error
					prov, pErr = openProvider(s)
					if pErr != nil {
						enc.Encode(view{Status: "corrupt_session"})
						return
					}
					srv = media.Server{Provider: s.providerKind(), ClientIdentifier: s.LastServer, UserID: s.UserID}
				}
				path, err := player.posters.Avatar(requestCtx, s.Scope, func(ctx context.Context) (io.ReadCloser, error) {
					return prov.Avatar(ctx, srv, s.Token)
				})
				if errors.Is(err, media.ErrUnauthorized) {
					enc.Encode(view{Status: "reauth"})
					return
				}
				if err != nil {
					enc.Encode(view{Status: "unavailable"})
					return
				}
				enc.Encode(map[string]string{"status": "avatar", "path": path})
				return
			case "poster_mode":
				enc.Encode(player.posterMode(request.Args))
				return
			case "sync_options", "sync_save":
				enc.Encode(manager.preferences(ctx, requestCtx, dir, request))
				return
			case "sync_status":
				enc.Encode(manager.syncRequest(requestCtx, dir))
				return
			case "ready_status":
				if len(request.Args) > 0 && request.Args[0] == "retry" {
					manager.wakeRetry(ctx, dir)
				}
				enc.Encode(manager.readinessWait(requestCtx, dir, request.Args))
				return
			case "home_shelves":
				enc.Encode(homeShelves(requestCtx, dir, request.Args, db, &cache, player))
				return
			case "link":
				if !linking.TryLock() {
					enc.Encode(view{Status: "busy"})
					return
				}
				defer linking.Unlock()
				enc.Encode(view{Status: run(requestCtx, dir, conn)})
				return
			}
			if request.Action == "serve" {
				return
			}
			action := request.Action
			v := browseWithStore(requestCtx, dir, action, request.Args, db, &cache)
			if v.Status == "unavailable" || v.Status == "reauth" {
				cache.clear()
			}
			if v.Status == "sections" {
				current, e := readSession(dir)
				if e != nil {
					enc.Encode(view{Status: "storage_error"})
					return
				}
				manager.ensure(ctx, requestCtx, current, &v)
				if action == "home" && !v.ChooseSync {
					r := manager.readiness(requestCtx, dir)
					if r["status"] == "prepare_error" {
						manager.wakeRetry(ctx, dir)
						r = manager.readiness(requestCtx, dir)
					}
					if r["status"] == "preparing" || r["status"] == "prepare_error" {
						enc.Encode(r)
						return
					}
				}
			}
			if (v.Page != nil || v.Item != nil) && v.serverRef != nil {
				current, e := readSession(dir)
				if e != nil {
					enc.Encode(view{Status: "storage_error"})
					return
				}
				// Poster grids don't need thousands of individual portraits, except season/episode shelves.
				if action == "page" && v.Status == "page" && v.Page != nil {
					if e = db.AttachCredits(requestCtx, current.Scope, v.Server, v.Page.Items); e != nil {
						enc.Encode(view{Status: "storage_error"})
						return
					}
				}
				prov, err := openProvider(current)
				if err != nil {
					enc.Encode(view{Status: "corrupt_session"})
					return
				}
				var api imageSource = prov
				if v.serverRef.AccessToken == "" {
					api = player.artwork(dir, current, prov)
				}
				if v.Page != nil {
					player.decoratePage(requestCtx, current.Scope, api, *v.serverRef, v.Page)
				}
				if v.Item != nil {
					single := media.Page{Items: []media.Item{*v.Item}}
					player.decoratePage(requestCtx, current.Scope, api, *v.serverRef, &single)
					*v.Item = single.Items[0]
				}
			}
			enc.Encode(v)
		}()
	}
}

// Linux Unix-domain paths have a short limit. Long Kodi profiles use a private
// per-user runtime directory and a stable hash rather than truncating the path.
func serviceSocketPath(dir string) (string, error) {
	path := filepath.Join(dir, "service.sock")
	if len([]byte(path)) <= 100 {
		return path, nil
	}
	runtimeDir := filepath.Join(os.TempDir(), fmt.Sprintf("cinebridge-%d", os.Getuid()))
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		return "", err
	}
	info, err := os.Lstat(runtimeDir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", errors.New("invalid runtime directory")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) {
		return "", errors.New("invalid runtime owner")
	}
	sum := sha256.Sum256([]byte(dir))
	return filepath.Join(runtimeDir, hex.EncodeToString(sum[:])+".sock"), nil
}
