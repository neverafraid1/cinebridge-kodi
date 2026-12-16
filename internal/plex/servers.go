package plex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

type verifiedEndpoint struct {
	base  string
	until time.Time
}

type probeFlight struct {
	done chan struct{}
	ok   bool
}

type endpointCache struct {
	mu     sync.RWMutex
	items  map[string]verifiedEndpoint
	probes map[string]*probeFlight
}

func (c *endpointCache) probe(ctx context.Context, key string, fn func() bool) bool {
	if c == nil {
		return fn()
	}
	c.mu.Lock()
	if c.probes == nil {
		c.probes = make(map[string]*probeFlight)
	}
	if f, ok := c.probes[key]; ok {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.ok
		case <-ctx.Done():
			return false
		}
	}
	f := &probeFlight{done: make(chan struct{})}
	c.probes[key] = f
	c.mu.Unlock()

	ok := fn()
	f.ok = ok
	c.mu.Lock()
	delete(c.probes, key)
	close(f.done)
	c.mu.Unlock()
	return ok
}

func (c *endpointCache) get(id string) string {
	if c == nil || id == "" {
		return ""
	}
	c.mu.RLock()
	e, ok := c.items[id]
	c.mu.RUnlock()
	if ok && time.Now().Before(e.until) {
		return e.base
	}
	return ""
}

func (c *endpointCache) set(id, base string) {
	if c == nil || id == "" || base == "" {
		return
	}
	c.mu.Lock()
	if c.items == nil {
		c.items = make(map[string]verifiedEndpoint)
	}
	c.items[id] = verifiedEndpoint{base: base, until: time.Now().Add(3 * time.Minute)}
	c.mu.Unlock()
}

func (c *endpointCache) drop(id, base string) {
	if c == nil || id == "" {
		return
	}
	c.mu.Lock()
	if e, ok := c.items[id]; ok && (base == "" || e.base == base) {
		delete(c.items, id)
	}
	c.mu.Unlock()
}

type API struct {
	id, resources string
	http          *http.Client
	verified      *endpointCache
}

func httpClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 32
	tr.MaxIdleConnsPerHost = 16
	tr.IdleConnTimeout = 90 * time.Second
	// Go would otherwise forward custom X-Plex-* headers on redirects.
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func identify(req *http.Request, id string) {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Product", "CineBridge for Kodi")
	req.Header.Set("X-Plex-Version", "0.3.0")
	req.Header.Set("X-Plex-Client-Identifier", id)
}

func NewAPI(id string) API {
	return API{
		id:        id,
		resources: "https://clients.plex.tv/api/v2/resources?includeHttps=1&includeRelay=1&includeIPv6=1",
		http:      httpClient(),
		verified:  &endpointCache{},
	}
}

func (a API) CloseIdleConnections() {
	if a.http != nil {
		a.http.CloseIdleConnections()
	}
}

var errNotFound = errors.New("not found")

func (a API) get(ctx context.Context, endpoint, token string, out any, page *Query) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	identify(req, a.id)
	if token != "" {
		req.Header.Set("X-Plex-Token", token)
	}
	if page != nil {
		req.Header.Set("X-Plex-Container-Start", strconv.Itoa(page.Start))
		req.Header.Set("X-Plex-Container-Size", strconv.Itoa(page.Size))
	}
	var res *http.Response
	for attempt := 0; attempt < 2; attempt++ {
		res, err = a.http.Do(req.Clone(ctx))
		if err == nil && !(res.StatusCode == 429 || res.StatusCode == 500 || res.StatusCode == 502 || res.StatusCode == 503 || res.StatusCode == 504) {
			break
		}
		if attempt == 1 {
			break
		}
		delay := 200 * time.Millisecond
		if res != nil {
			if seconds, e := strconv.Atoi(res.Header.Get("Retry-After")); e == nil && seconds >= 0 {
				delay = time.Duration(min(seconds, 2)) * time.Second
			}
			res.Body.Close()
			res = nil
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ErrUnavailable
		case <-timer.C:
		}
	}
	if err != nil || res == nil {
		return nil, ErrUnavailable
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 401, 403:
		return nil, ErrUnauthorized
	case 404:
		return nil, errNotFound
	case 200:
		if json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(out) == nil {
			return res.Header, nil
		}
	}
	return nil, ErrUnavailable
}

func (a API) Servers(ctx context.Context, accountToken string) ([]Server, error) {
	if accountToken == "" {
		return nil, ErrUnauthorized
	}
	var devices []Server
	if _, err := a.get(ctx, a.resources, accountToken, &devices, nil); err != nil {
		return nil, err
	}
	servers := []Server{}
	seen := map[string]bool{}
	for _, d := range devices {
		if d.ClientIdentifier == "" || seen[d.ClientIdentifier] {
			continue
		}
		for kind := range strings.SplitSeq(d.Provides, ",") {
			if strings.TrimSpace(kind) == "server" {
				seen[d.ClientIdentifier] = true
				d.Provider = media.ProviderPlex
				servers = append(servers, d)
				break
			}
		}
	}
	return servers, nil
}

func endpoints(s Server) []string {
	var groups [4][]string
	seen := map[string]bool{}
	for _, c := range s.Connections {
		u, err := url.Parse(c.URI)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			continue
		}
		rank := 2
		switch {
		case c.Local && !c.Relay && u.Scheme == "https":
			rank = 0
		case c.Local && !c.Relay && u.Scheme == "http" && !s.HTTPSRequired:
			addr, err := netip.ParseAddr(u.Hostname())
			if err != nil || !addr.IsPrivate() {
				continue
			}
			rank = 1
		case u.Scheme != "https":
			continue
		case c.Relay:
			rank = 3
		}
		base := strings.TrimRight(u.String(), "/")
		if !seen[base] {
			groups[rank] = append(groups[rank], base)
			seen[base] = true
		}
	}
	var all []string
	for _, group := range groups {
		all = append(all, group...)
	}
	return all
}

type container struct {
	SearchResult            []struct{ Metadata Item }
	Directory               []Section
	Metadata                []Item
	Size, Offset, TotalSize *int
	Title1, Title2          string
}

func (a API) orderedEndpoints(s Server) []string {
	all := endpoints(s)
	cached := a.verified.get(s.ClientIdentifier)
	if cached == "" || len(all) <= 1 {
		return all
	}
	for i, base := range all {
		if base == cached {
			if i > 0 {
				reordered := make([]string, 0, len(all))
				reordered = append(reordered, cached)
				reordered = append(reordered, all[:i]...)
				reordered = append(reordered, all[i+1:]...)
				return reordered
			}
			return all
		}
	}
	return all
}

// Only send a server's token after that endpoint has identified itself.
func (a API) media(ctx context.Context, s Server, path string, page *Query) (*container, http.Header, error) {
	if s.AccessToken == "" || s.ClientIdentifier == "" {
		return nil, nil, ErrUnauthorized
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	for _, base := range a.orderedEndpoints(s) {
		if ctx.Err() != nil {
			break
		}
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		var data struct{ MediaContainer *container }
		headers, err := a.get(ctx, base+path, s.AccessToken, &data, page)
		if err == errNotFound && path == "/library/sections/all" {
			// Older PMS versions expose the directory at /library/sections.
			headers, err = a.get(ctx, base+"/library/sections", s.AccessToken, &data, nil)
		}
		if err == ErrUnauthorized || err == errNotFound {
			if err == ErrUnauthorized {
				a.verified.drop(s.ClientIdentifier, base)
			}
			return nil, nil, err
		}
		if err == nil && data.MediaContainer != nil {
			return data.MediaContainer, headers, nil
		}
		a.verified.drop(s.ClientIdentifier, base)
	}
	return nil, nil, ErrUnavailable
}

func (a API) Sections(ctx context.Context, s Server) ([]Section, error) {
	c, _, err := a.media(ctx, s, "/library/sections/all", nil)
	if err != nil {
		return nil, err
	}
	if c.Directory == nil && (c.Size == nil || *c.Size != 0) {
		return nil, ErrUnavailable
	}
	var sections []Section
	for _, section := range c.Directory {
		if (section.Type == "movie" || section.Type == "show") && validKey(section.Key) {
			sections = append(sections, section)
		}
	}
	return sections, nil
}
