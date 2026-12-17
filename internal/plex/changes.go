package plex

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"

	plexapi "github.com/cplieger/plexapi/v3"
)

// Return one extra row to signal a large import without retrying other endpoints.
type identifiedTransport struct {
	id     string
	base   http.RoundTripper
	unauth *atomic.Bool
}

func (t identifiedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	copy := req.Clone(req.Context())
	identify(copy, t.id)
	res, err := t.base.RoundTrip(copy)
	if err == nil && res != nil && (res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden) && t.unauth != nil {
		t.unauth.Store(true)
	}
	return res, err
}

// Changes uses plexapi's bounded updated-at iterator after our discovery and
// identity checks. Its records only drive refreshes of our own catalogue.
func (a API) Changes(ctx context.Context, s Server, section, kind string, since int64) ([]Change, error) {
	if !validKey(section) || s.AccessToken == "" || s.ClientIdentifier == "" || since < 0 {
		return nil, ErrUnavailable
	}
	typ := map[string]int{"movie": 1, "show": 2, "season": 3, "episode": 4}[kind]
	if typ == 0 {
		return nil, ErrUnavailable
	}
	if kind == "show" || kind == "season" {
		return a.parentChanges(ctx, s, section, kind, typ, since)
	}
	for _, base := range a.orderedEndpoints(s) {
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		hc := *a.http
		transport := hc.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		var unauth atomic.Bool
		hc.Transport = identifiedTransport{a.id, transport, &unauth}
		client, err := plexapi.New(base, plexapi.Token(s.AccessToken), plexapi.WithHTTPClient(&hc), plexapi.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
		if err != nil {
			continue
		}
		changes := []Change{}
		failed := false
		for item, e := range client.UpdatedSince(ctx, plexapi.RatingKey(section), typ, since, 200, nil) {
			if e != nil {
				failed = true
				break
			}
			if item.Type != kind || !validKey(item.RatingKey) {
				failed = true
				break
			}
			if (kind == "season" || kind == "episode") && !validKey(item.ParentRatingKey) {
				failed = true
				break
			}
			changes = append(changes, Change{Kind: kind, Key: item.RatingKey, Parent: item.ParentRatingKey, Grandparent: item.GrandparentRatingKey, UpdatedAt: int64(item.UpdatedAt)})
			if len(changes) > ChangeLimit {
				return changes, nil
			}
		}
		if unauth.Load() {
			return nil, ErrUnauthorized
		}
		if !failed {
			return changes, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, ErrUnavailable
}

// The upstream iterator currently covers movies and episodes. Plex exposes the
// same timestamp filter for shows and seasons; validate ordering and paging here.
func (a API) parentChanges(ctx context.Context, s Server, section, kind string, typ int, since int64) ([]Change, error) {
	query := Query{Kind: kind, Key: section, Size: PageSize}
	seen := map[string]bool{}
	var changes []Change
	last := since
	path := fmt.Sprintf("/library/sections/%s/all?type=%d&sort=updatedAt:asc&updatedAt>=%d", section, typ, since)
	for {
		c, h, err := a.media(ctx, s, path, &query)
		if err != nil {
			return nil, err
		}
		for _, item := range c.Metadata {
			if item.Type != kind || !validKey(item.RatingKey) || item.Title == "" {
				return nil, ErrUnavailable
			}
		}
		page, err := c.page(query, h)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			if item.UpdatedAt < last || seen[item.RatingKey] || (kind == "season" && !validKey(item.ParentRatingKey)) {
				return nil, ErrUnavailable
			}
			seen[item.RatingKey] = true
			last = item.UpdatedAt
			changes = append(changes, Change{Kind: kind, Key: item.RatingKey, Parent: item.ParentRatingKey, Grandparent: item.GrandparentRatingKey, UpdatedAt: item.UpdatedAt})
			if len(changes) > ChangeLimit {
				return changes, nil
			}
		}
		if page.Next == 0 {
			return changes, nil
		}
		if page.Next <= query.Start || page.Size <= 0 || page.Size > PageSize {
			return nil, ErrUnavailable
		}
		query.Start, query.Size = page.Next, page.Size
	}
}
