package plex

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLink(t *testing.T) {
	for _, mode := range []string{"linked", "expired", "cancel", "wrongID"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Plex-Client-Identifier") != "device" {
					t.Error("wrong device")
				}
				calls++
				if calls == 1 {
					if r.Method != "POST" || r.URL.Query().Get("strong") != "false" {
						t.Error("expected short code")
					}
					fmt.Fprint(w, `{"id":7,"code":"AB12","expiresIn":30}`)
					return
				}
				if r.Method != "GET" || r.URL.Path != "/7" || r.URL.Query().Get("code") != "AB12" {
					t.Error("bad poll")
				}
				switch mode {
				case "expired":
					w.WriteHeader(404)
				case "wrongID":
					fmt.Fprint(w, `{"id":8,"authToken":"unexpected"}`)
				case "cancel":
					t.Error("poll after cancel")
				default:
					if calls == 2 {
						fmt.Fprint(w, `{"id":7,"authToken":null}`)
						return
					}
					fmt.Fprint(w, `{"id":7,"authToken":"ok"}`)
				}
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			c := client{srv.URL, "device", srv.Client(), time.Millisecond}
			token, err := c.link(ctx, func(code string, ttl int) error {
				if code != "AB12" || ttl != 30 {
					t.Fatal("bad prompt")
				}
				if mode == "cancel" {
					cancel()
				}
				return nil
			})
			if mode == "linked" {
				if token != "ok" || err != nil {
					t.Fatal("not linked")
				}
				return
			}
			if err == nil || token != "" {
				t.Fatal("unexpected login")
			}
			if mode == "expired" && !errors.Is(err, ErrExpired) {
				t.Fatal(err)
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}
