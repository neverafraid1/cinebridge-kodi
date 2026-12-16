package plex

import (
	"context"
	"io"
	"net/http"
	"net/url"
)

func avatarURL(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.User == nil && (u.Host == "plex.tv" || u.Host == "assets.plex.tv")
}

// Avatar authenticates only the profile lookup. The public image and its
// CDN redirect use a new request without account or server headers.
func (a API) Avatar(ctx context.Context, _ Server, token string) (io.ReadCloser, error) {
	var user struct{ Thumb string }
	if token == "" {
		return nil, ErrUnauthorized
	}
	if _, err := a.get(ctx, "https://plex.tv/api/v2/user", token, &user, nil); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, user.Thumb, nil)
	if err != nil || !avatarURL(req.URL) {
		return nil, ErrUnavailable
	}
	client := *a.http
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) > 2 || !avatarURL(next.URL) {
			return http.ErrUseLastResponse
		}
		return nil
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, ErrUnavailable
	}
	return res.Body, nil
}
