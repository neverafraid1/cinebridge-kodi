package plex

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestAvatarCredentials(t *testing.T) {
	for _, host := range []string{"assets.plex.tv", "untrusted.invalid"} {
		client := httpClient()
		client.Transport = captureTransport(func(r *http.Request) (*http.Response, error) {
			resp := &http.Response{StatusCode: 200, Header: make(http.Header), Body: http.NoBody}
			if r.URL.Path == "/api/v2/user" {
				if r.URL.Host != "plex.tv" || r.Header.Get("X-Plex-Token") != "account" {
					t.Fatal("wrong account request")
				}
				resp.Body = io.NopCloser(strings.NewReader(`{"thumb":"https://plex.tv/avatar"}`))
				return resp, nil
			}
			if r.Header.Get("X-Plex-Token") != "" {
				t.Fatal("credential in image request")
			}
			switch r.URL.Host {
			case "plex.tv":
				resp.StatusCode = 302
				resp.Header.Set("Location", "https://"+host+"/image")
			case "assets.plex.tv":
			default:
				t.Fatal("followed an untrusted redirect")
			}
			return resp, nil
		})
		body, err := (API{http: client}).Avatar(context.Background(), Server{}, "account")
		if body != nil {
			body.Close()
		}
		if (err == nil) != (host == "assets.plex.tv") {
			t.Fatal(host, err)
		}
	}
}
