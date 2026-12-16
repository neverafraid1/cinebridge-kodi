package plex

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestChangesUsesVerifiedServerToken(t *testing.T) {
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/identity" {
			if r.Header.Get("X-Plex-Token") != "" {
				t.Error("identity leaked token")
			}
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"server"}}`)
			return
		}
		calls++
		if r.Header.Get("X-Plex-Token") != "server-token" || r.Header.Get("X-Plex-Client-Identifier") != "device" {
			t.Error("wrong headers")
		}
		if r.URL.Path != "/library/sections/1/all" || r.URL.Query().Get("type") != "4" {
			t.Error("wrong endpoint")
		}
		fmt.Fprint(w, `{"MediaContainer":{"size":1,"totalSize":1,"Metadata":[{"ratingKey":"30","parentRatingKey":"20","grandparentRatingKey":"10","type":"episode","updatedAt":1001}]}}`)
	}))
	defer srv.Close()
	a := API{id: "device", http: srv.Client()}
	server := Server{ClientIdentifier: "server", AccessToken: "server-token", Connections: []Connection{{URI: srv.URL, Local: true}}}
	changes, err := a.Changes(context.Background(), server, "1", "episode", 1000)
	if err != nil || len(changes) != 1 || changes[0].Parent != "20" {
		t.Fatal(changes, err)
	}
	server.ClientIdentifier = "wrong"
	if _, err = a.Changes(context.Background(), server, "1", "episode", 1000); err == nil || calls != 1 {
		t.Fatal("identity mismatch accepted")
	}
}

func TestParentChangesPagingAndFilter(t *testing.T) {
	pages := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/identity" {
			fmt.Fprint(w, `{"MediaContainer":{"machineIdentifier":"server"}}`)
			return
		}
		pages++
		if r.Header.Get("X-Plex-Token") != "server-token" || r.URL.Query().Get("updatedAt>") != "1000" {
			t.Error("filter or token missing")
		}
		fmt.Fprint(w, `{"MediaContainer":{"size":1,"totalSize":1,"Metadata":[{"ratingKey":"3","parentRatingKey":"2","type":"season","title":"season","updatedAt":1001}]}}`)
	}))
	defer srv.Close()
	a := API{id: "device", http: srv.Client()}
	server := Server{ClientIdentifier: "server", AccessToken: "server-token", Connections: []Connection{{URI: srv.URL, Local: true}}}
	changes, err := a.Changes(context.Background(), server, "1", "season", 1000)
	if err != nil || pages != 1 || len(changes) != 1 || changes[0].Parent != "2" {
		t.Fatal(changes, pages, err)
	}
}
