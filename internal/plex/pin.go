package plex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

var ErrExpired = errors.New("link code expired")

type client struct {
	base, id string
	http     *http.Client
	interval time.Duration
}

type pin struct {
	ID        int64
	Code      string
	ExpiresIn int
	AuthToken string
}

func (c client) request(ctx context.Context, method, path string) (pin, error) {
	var p pin
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, nil)
	if err != nil {
		return p, errors.New("invalid endpoint")
	}
	identify(req, c.id)
	res, err := c.http.Do(req)
	if err != nil {
		return p, errors.New("cannot reach Plex")
	}
	defer res.Body.Close()
	if method == "GET" && (res.StatusCode == 404 || res.StatusCode == 410) {
		return p, ErrExpired
	}
	if res.StatusCode/100 != 2 {
		return p, fmt.Errorf("Plex HTTP %d", res.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&p) != nil {
		return p, errors.New("invalid Plex response")
	}
	return p, nil
}

// Link only exposes the short code to the Kodi UI. The token stays in the backend.
func Link(ctx context.Context, id string, show func(string, int) error) (string, error) {
	c := client{"https://plex.tv/api/v2/pins", id, httpClient(), 2 * time.Second}
	return c.link(ctx, show)
}

func (c client) link(ctx context.Context, show func(string, int) error) (string, error) {
	p, err := c.request(ctx, "POST", "?strong=false")
	if err != nil {
		return "", err
	}
	if p.ID <= 0 || len(p.Code) != 4 || p.ExpiresIn <= 0 {
		return "", errors.New("invalid short code")
	}
	for _, r := range p.Code {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return "", errors.New("invalid code character")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.ExpiresIn)*time.Second)
	defer cancel()
	if err := show(p.Code, p.ExpiresIn); err != nil {
		return "", err
	}
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "", ErrExpired
			}
			return "", ctx.Err()
		case <-time.After(c.interval):
		}
		result, err := c.request(ctx, "GET", fmt.Sprintf("/%d?code=%s", p.ID, url.QueryEscape(p.Code)))
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", ErrExpired
		}
		if err != nil {
			return "", err
		}
		if result.ID != p.ID {
			return "", errors.New("mismatched pin")
		}
		if result.AuthToken != "" {
			return result.AuthToken, nil
		}
	}
}
