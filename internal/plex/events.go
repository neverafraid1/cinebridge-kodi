package plex

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

func libraryEvents(b []byte, emit func(LibraryEvent)) {
	type entry struct {
		Identifier, MetadataState string
		State, SectionID          json.RawMessage
	}
	type payload struct {
		Type          string
		TimelineEntry []entry
		Children      []entry `json:"_children"`
	}
	var msg struct {
		NotificationContainer *payload
		payload
	}
	if json.Unmarshal(b, &msg) != nil {
		return
	}
	data := msg.NotificationContainer
	if data == nil {
		data = &msg.payload
	}
	if data.Type != "timeline" {
		return
	}
	rows := data.TimelineEntry
	if len(rows) == 0 {
		rows = data.Children
	}
	for _, entry := range rows {
		if entry.Identifier != "" && entry.Identifier != "com.plexapp.plugins.library" {
			continue
		}
		state := strings.Trim(string(entry.State), string('"'))
		if state != "5" && state != "9" && !(state == "0" && entry.MetadataState == "created") {
			continue
		}
		section := strings.Trim(string(entry.SectionID), string('"'))
		if !validKey(section) {
			section = ""
		}
		emit(LibraryEvent{Section: section, Deleted: state == "9"})
	}
}

// Watch uses the same endpoint ordering and identity checks as normal PMS
// requests. The server token stays in the upgrade headers, never in the URL.
func (a API) Watch(ctx context.Context, s Server, connected func(), emit func(LibraryEvent)) error {
	if s.ClientIdentifier == "" || s.AccessToken == "" {
		return ErrUnauthorized
	}
	for _, base := range a.orderedEndpoints(s) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		h := http.Header{}
		h.Set("X-Plex-Token", s.AccessToken)
		h.Set("X-Plex-Client-Identifier", a.id)
		h.Set("X-Plex-Product", "CineBridge for Kodi")
		h.Set("Accept", "application/json")
		dialer := websocket.Dialer{HandshakeTimeout: 6 * time.Second}
		if transport, ok := a.http.Transport.(*http.Transport); ok {
			dialer.TLSClientConfig = transport.TLSClientConfig
		}
		endpoint := "ws" + strings.TrimPrefix(base, "http")
		ws, resp, err := dialer.DialContext(ctx, endpoint+"/:/websockets/notifications", h)
		if err != nil && resp != nil && resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			ws, resp, err = dialer.DialContext(ctx, endpoint+"/:/websocket/notifications", h)
		}
		if err != nil {
			if resp != nil {
				status := resp.StatusCode
				resp.Body.Close()
				if status == http.StatusUnauthorized || status == http.StatusForbidden {
					return ErrUnauthorized
				}
			}
			continue
		}
		defer ws.Close()
		defer context.AfterFunc(ctx, func() { ws.Close() })()
		ws.SetReadLimit(1 << 20)
		ws.SetPongHandler(func(string) error { return ws.SetReadDeadline(time.Now().Add(90 * time.Second)) })
		done := make(chan struct{})
		defer close(done)
		go func() {
			tick := time.NewTicker(30 * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-done:
					return
				case <-tick.C:
					if ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
						ws.Close()
						return
					}
				}
			}
		}()
		connected()
		for ctx.Err() == nil {
			ws.SetReadDeadline(time.Now().Add(90 * time.Second))
			_, b, e := ws.ReadMessage()
			if e != nil {
				return ErrUnavailable
			}
			libraryEvents(b, emit)
		}
		return ctx.Err()
	}
	return ErrUnavailable
}
