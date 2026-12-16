package main

import (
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
	"sync"
	"syscall"
	"time"

	"github.com/neverafraid1/plexbridge-kodi/internal/plex"
	"github.com/neverafraid1/plexbridge-kodi/internal/progress"
	"github.com/neverafraid1/plexbridge-kodi/internal/store"
)

type serviceRequest struct {
	Action string   `json:"action"`
	Args   []string `json:"args"`
}

// A lock prevents a second service from removing a live service's socket.
func serve(ctx context.Context, dir string) error {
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
	db, err := store.Open(dir)
	if err != nil {
		return err
	}
	defer db.Close()
	player, err := newPlayer(db)
	if err != nil {
		return err
	}
	defer player.close()
	var progressMu sync.Mutex
	manager := &syncManager{db: db, progressMu: &progressMu, active: func(record progress.Record) bool { return player.playingItem(record.Scope, record.Server, record.Key) }}
	defer manager.stop()
	go func() { <-ctx.Done(); listener.Close() }()
	var mutex sync.RWMutex
	var cache discovery
	var clients sync.WaitGroup
	defer clients.Wait()
	for {
		conn, e := listener.Accept()
		if e != nil {
			if ctx.Err() != nil {
				return nil
			}
			return e
		}
		clients.Add(1)
		go func() {
			defer clients.Done()
			defer conn.Close()
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			var request serviceRequest
			if json.NewDecoder(io.LimitReader(conn, 8192)).Decode(&request) != nil {
				return
			}
			conn.SetReadDeadline(time.Time{})
			requestCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			go func() { var b [1]byte; conn.Read(b[:]); cancel() }()
			switch request.Action {
			case "select", "logout", "link", "reset_session", "sync_now", "sync_save", "home":
				mutex.Lock()
				defer mutex.Unlock()
			default:
				mutex.RLock()
				defer mutex.RUnlock()
			}
			conn.SetWriteDeadline(time.Now().Add(90 * time.Second))
			if request.Action == "link" {
				conn.SetWriteDeadline(time.Time{})
			}
			if requestCtx.Err() != nil {
				return
			}
			enc := json.NewEncoder(conn)
			var previous session
			if request.Action == "logout" || request.Action == "select" || request.Action == "reset_session" {
				previous, _ = readSession(dir)
			}
			if request.Action == "play_details" || request.Action == "play_prepare" || request.Action == "play_end" || request.Action == "item_details" || request.Action == "play_event" || request.Action == "progress_pending" || request.Action == "progress_resolve" || request.Action == "progress_compare" || request.Action == "watch_mark" || request.Action == "rating_set" {
				progressMu.Lock()
				result := player.command(requestCtx, dir, request)
				progressMu.Unlock()
				enc.Encode(result)
				return
			}
			if request.Action == "sync_options" || request.Action == "sync_save" {
				enc.Encode(manager.preferences(ctx, requestCtx, dir, request))
				return
			}
			if request.Action == "sync_now" || request.Action == "sync_status" {
				current, e := readSession(dir)
				if e != nil || current.Token == "" || current.Scope == "" || current.LastServer == "" {
					enc.Encode(map[string]string{"status": "invalid"})
					return
				}
				selected, _, e := db.Selection(requestCtx, current.Scope, current.LastServer)
				if e != nil {
					enc.Encode(view{Status: "storage_error"})
					return
				}
				if selected != nil && len(selected) == 0 {
					enc.Encode(map[string]string{"status": "sync_status", "state": "online"})
					return
				}
				if request.Action == "sync_status" {
					enc.Encode(manager.status())
					return
				}
				manager.stop()
				if db.ForceSync(requestCtx, current.Scope, current.LastServer) != nil {
					enc.Encode(map[string]string{"status": "storage_error"})
					return
				}
				manager.start(ctx, current)
				enc.Encode(manager.status())
				return
			}
			if request.Action == "link" {
				enc.Encode(map[string]string{"status": run(requestCtx, dir, conn)})
				return
			}
			if request.Action == "serve" {
				return
			}
			v := browseWithStore(requestCtx, dir, request.Action, request.Args, db, &cache)
			if v.Status == "unavailable" || v.Status == "reauth" {
				cache.clear()
			}
			signedOut := (request.Action == "logout" || request.Action == "reset_session") && v.Status == "login"
			switched := request.Action == "select" && v.Status == "sections" && previous.LastServer != v.Server
			if signedOut || switched {
				manager.stop()
				player.clear()
				player.clearImages()
				if v.Status == "login" {
					cache.clear()
				}
			}
			if request.Action == "logout" && v.Status == "login" && previous.Scope != "" {
				if err := db.ClearScope(ctx, previous.Scope); err != nil {
					v.Status = "storage_error"
				}
			}
			if v.Status == "sections" {
				if current, e := readSession(dir); e == nil {
					_, configured, err := db.Selection(requestCtx, current.Scope, current.LastServer)
					if err == nil && !configured {
						// Never start an unrequested full scan while the first selection dialog is open.
						var initial store.Selection
						if switched {
							initial = store.Selection{}
							v.ChooseSync = true
						}
						err = db.SetSelection(ctx, current.Scope, current.LastServer, initial)
					}
					if err != nil {
						enc.Encode(view{Status: "storage_error"})
						return
					}
					manager.start(ctx, current)
				}
			}
			if v.Page != nil && v.serverRef != nil {
				if current, e := readSession(dir); e == nil {
					api := plex.NewAPI(current.ClientID)
					for i := range v.Page.Items {
						player.decorate(api, *v.serverRef, &v.Page.Items[i])
					}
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
	runtimeDir := filepath.Join(os.TempDir(), fmt.Sprintf("plexbridge-%d", os.Getuid()))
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
