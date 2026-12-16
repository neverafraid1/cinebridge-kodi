package plex

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

func TestWatchTimeline(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(fmt.Sprint(fallback), func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/identity" {
					if r.Header.Get("X-Plex-Token") != "" {
						t.Error("identity received token")
					}
					fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
					return
				}
				if r.URL.RawQuery != "" || r.Header.Get("X-Plex-Token") != "server" {
					t.Error("incorrect upgrade credentials")
				}
				if fallback && r.URL.Path == "/:/websockets/notifications" {
					http.NotFound(w, r)
					return
				}
				want := "/:/websockets/notifications"
				if fallback {
					want = "/:/websocket/notifications"
				}
				if r.URL.Path != want {
					t.Error("invalid websocket endpoint")
					return
				}
				c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer c.Close()
				for _, data := range []string{
					`{"NotificationContainer":{"type":"playing","TimelineEntry":[{"state":5}]}}`,
					`{"NotificationContainer":{"type":"timeline","TimelineEntry":[{"state":0,"metadataState":"created","sectionID":1},{"state":5,"sectionID":"2"},{"state":3},{"identifier":"other","state":5}]}}`,
					`{"type":"timeline","_children":[{"state":"9","sectionID":"3"}]}`,
				} {
					if c.WriteMessage(websocket.TextMessage, []byte(data)) != nil {
						return
					}
				}
				c.SetReadDeadline(time.Now().Add(2 * time.Second))
				c.ReadMessage()
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			connected := false
			var rows []LibraryEvent
			api := API{id: "bridge", http: srv.Client()}
			api.Watch(ctx, Server{ClientIdentifier: "machine", AccessToken: "server", Connections: []Connection{{URI: srv.URL}}}, func() { connected = true }, func(e LibraryEvent) {
				rows = append(rows, e)
				if len(rows) == 3 {
					cancel()
				}
			})
			if !connected || len(rows) != 3 || rows[0].Section != "1" || rows[1].Section != "2" || rows[2] != (LibraryEvent{Section: "3", Deleted: true}) || ctx.Err() != context.Canceled {
				t.Fatal("unexpected timeline", connected, rows)
			}
		})
	}
}

func TestWatchReturnsUnauthorizedOn401(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/identity" {
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"machine"}}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	api := API{id: "bridge", http: srv.Client()}
	err := api.Watch(context.Background(), Server{
		ClientIdentifier: "machine",
		AccessToken:      "expired",
		Connections:      []Connection{{URI: srv.URL}},
	}, func() {}, func(LibraryEvent) {})
	if err != media.ErrUnauthorized {
		t.Fatalf("expected ErrUnauthorized on 401 websocket handshake, got %v", err)
	}
}
