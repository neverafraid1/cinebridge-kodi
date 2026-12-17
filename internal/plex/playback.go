package plex

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

var partPath = regexp.MustCompile(`^/library/parts/[0-9]+/[0-9]+/[A-Za-z0-9._~-]+$`)

type rawPart struct {
	Key    string
	Stream []Stream
}
type rawVersion struct {
	ID                                    int64
	Container, VideoCodec, AudioCodec     string
	AudioProfile                          string
	Width, Height, Bitrate, AudioChannels int
	Part                                  []rawPart
}

func (m *rawVersion) UnmarshalJSON(b []byte) error {
	type plain rawVersion
	var wire struct {
		*plain
		ID            media.FlexInt64 `json:"id"`
		Width         media.FlexInt   `json:"width"`
		Height        media.FlexInt   `json:"height"`
		Bitrate       media.FlexInt   `json:"bitrate"`
		AudioChannels media.FlexInt   `json:"audioChannels"`
	}
	wire.plain = (*plain)(m)
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	m.ID = int64(wire.ID)
	m.Width = int(wire.Width)
	m.Height = int(wire.Height)
	m.Bitrate = int(wire.Bitrate)
	m.AudioChannels = int(wire.AudioChannels)
	return nil
}

type rawMarker struct {
	Type            string          `json:"type"`
	StartTimeOffset media.FlexInt64 `json:"startTimeOffset"`
	EndTimeOffset   media.FlexInt64 `json:"endTimeOffset"`
}

type rawExtra struct {
	RatingKey string       `json:"ratingKey"`
	Title     string       `json:"title"`
	Subtype   string       `json:"subtype"`
	Media     []rawVersion `json:"Media"`
}

type rawDetails struct {
	Item
	Media  []rawVersion
	Marker []rawMarker
	Extras struct {
		Metadata []rawExtra `json:"Metadata"`
	}
}

func (r *rawDetails) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &r.Item); err != nil {
		return err
	}
	r.Item.Media = nil
	var wire struct {
		Media  []rawVersion `json:"Media"`
		Marker []rawMarker  `json:"Marker"`
		Extras struct {
			Metadata []rawExtra `json:"Metadata"`
		} `json:"Extras"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	r.Media = wire.Media
	r.Marker = wire.Marker
	r.Extras = wire.Extras
	return nil
}

func (a API) identifyServer(ctx context.Context, base string, s Server) bool {
	if s.ClientIdentifier == "" {
		return false
	}
	if a.verified.get(s.ClientIdentifier) == base {
		return true
	}
	return a.verified.probe(ctx, s.ClientIdentifier+"\x00"+base, func() bool {
		if a.verified.get(s.ClientIdentifier) == base {
			return true
		}
		attempt, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		var v struct {
			MediaContainer struct{ MachineIdentifier string }
		}
		_, err := a.get(attempt, base+"/identity", "", &v, nil)
		if err == nil && v.MediaContainer.MachineIdentifier == s.ClientIdentifier {
			a.verified.set(s.ClientIdentifier, base)
			return true
		}
		return false
	})
}

func (a API) details(ctx context.Context, s Server, key string, extraQuery string) (rawDetails, error) {
	if s.AccessToken == "" || s.ClientIdentifier == "" {
		return rawDetails{}, ErrUnauthorized
	}
	if !validKey(key) {
		return rawDetails{}, ErrUnavailable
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
		var v struct {
			MediaContainer *struct{ Metadata []rawDetails }
		}
		_, err := a.get(ctx, base+"/library/metadata/"+key+extraQuery, s.AccessToken, &v, nil)
		if err == ErrUnauthorized || err == errNotFound {
			if err == ErrUnauthorized {
				a.verified.drop(s.ClientIdentifier, base)
			}
			return rawDetails{}, err
		}
		if err != nil || v.MediaContainer == nil || len(v.MediaContainer.Metadata) != 1 {
			a.verified.drop(s.ClientIdentifier, base)
			continue
		}
		item := v.MediaContainer.Metadata[0]
		if item.RatingKey != key || (item.Type != "movie" && item.Type != "episode" && item.Type != "show" && item.Type != "season" && item.Type != "clip") {
			return rawDetails{}, ErrUnavailable
		}
		return item, nil
	}
	return rawDetails{}, ErrUnavailable
}

func (a API) PlaybackDetails(ctx context.Context, s Server, key string) (PlaybackDetails, error) {
	d, err := a.details(ctx, s, key, "?includeMarkers=1&includeExtras=1")
	if err != nil {
		return PlaybackDetails{}, err
	}
	return playbackDetails(d)
}

func playbackDetails(d rawDetails) (PlaybackDetails, error) {
	if d.Type != "movie" && d.Type != "episode" && d.Type != "clip" {
		return PlaybackDetails{}, media.ErrUnsupported
	}
	result := PlaybackDetails{
		RatingKey:            d.RatingKey,
		ParentRatingKey:      d.ParentRatingKey,
		GrandparentRatingKey: d.GrandparentRatingKey,
		ParentIndex:          d.ParentIndex,
		Index:                d.Index,
		Type:                 d.Type,
		Title:                d.Title,
		ClearLogo:            d.ClearLogo,
		Duration:             d.Duration,
		ViewOffset:           d.ViewOffset,
		ViewCount:            d.ViewCount,
		LastViewedAt:         d.LastViewedAt,
		Versions:             []Version{},
	}
	for _, m := range d.Media {
		if m.ID <= 0 || len(m.Part) != 1 || !partPath.MatchString(m.Part[0].Key) || strings.Contains(m.Part[0].Key, "..") {
			continue
		}
		streams := append([]Stream(nil), m.Part[0].Stream...)
		for i := range streams {
			streams[i].External = streams[i].Key != ""
			if streams[i].External && streams[i].StreamType == 3 {
				if externalSubtitleExt(streams[i].Codec) == "" || !subtitlePath.MatchString(streams[i].Key) {
					streams[i].StreamType = 0
				}
			}
			streams[i].Key = ""
		}
		var videoMeta media.MediaInfo
		videoMeta.ApplyVideoStreams(streams)
		result.Versions = append(result.Versions, Version{
			ID:            strconv.FormatInt(m.ID, 10),
			Container:     m.Container,
			VideoCodec:    m.VideoCodec,
			AudioCodec:    m.AudioCodec,
			AudioProfile:  m.AudioProfile,
			AudioChannels: media.FlexInt(m.AudioChannels),
			DynamicRange:  videoMeta.DynamicRange,
			DVProfile:     videoMeta.DVProfile,
			Width:         m.Width,
			Height:        m.Height,
			Bitrate:       m.Bitrate,
			Streams:       streams,
		})
	}
	for _, mk := range d.Marker {
		kind := strings.ToLower(strings.TrimSpace(mk.Type))
		if (kind == "intro" || kind == "credits") && mk.EndTimeOffset > mk.StartTimeOffset {
			result.Markers = append(result.Markers, media.Marker{
				Type:    kind,
				StartMs: int64(mk.StartTimeOffset),
				EndMs:   int64(mk.EndTimeOffset),
			})
		}
	}
	for _, ex := range d.Extras.Metadata {
		if !validKey(ex.RatingKey) || ex.Title == "" {
			continue
		}
		playable := false
		for _, m := range ex.Media {
			if m.ID > 0 && len(m.Part) == 1 && partPath.MatchString(m.Part[0].Key) && !strings.Contains(m.Part[0].Key, "..") {
				playable = true
				break
			}
		}
		if playable {
			result.Extras = append(result.Extras, media.Extra{
				RatingKey: ex.RatingKey,
				Title:     ex.Title,
				Subtype:   strings.ToLower(ex.Subtype),
			})
		}
	}
	return result, nil
}

func isRedirectStatus(code int) bool {
	return code == http.StatusMovedPermanently ||
		code == http.StatusFound ||
		code == http.StatusSeeOther ||
		code == http.StatusTemporaryRedirect ||
		code == http.StatusPermanentRedirect
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "" {
		return false
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	return false
}

func resolveRedirectURL(base *url.URL, loc string) (*url.URL, bool) {
	loc = strings.TrimSpace(loc)
	if base == nil || loc == "" || len(loc) > 8192 {
		return nil, false
	}
	u, err := base.Parse(loc)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, false
	}
	// Never allow a remote server to redirect Kodi or Go onto a local/loopback address.
	if !isLoopbackHost(base.Hostname()) && isLoopbackHost(u.Hostname()) {
		return nil, false
	}
	return u, true
}

// allowTokenRedirect permits forwarding X-Plex-Token only to the identical
// origin (scheme + host:port) or an HTTP->HTTPS upgrade on the same hostname
// that passes X-Plex-Machine-Identifier verification. HTTPS->HTTP downgrades
// and unverified ports never receive the token.
func (a API) allowTokenRedirect(ctx context.Context, s Server, from, target *url.URL) bool {
	if from == nil || target == nil {
		return false
	}
	if strings.EqualFold(from.Scheme, "https") && !strings.EqualFold(target.Scheme, "https") {
		return false
	}
	if strings.EqualFold(target.Scheme, from.Scheme) && strings.EqualFold(target.Host, from.Host) {
		return true
	}
	if strings.EqualFold(from.Scheme, "http") && strings.EqualFold(target.Scheme, "https") && strings.EqualFold(target.Hostname(), from.Hostname()) {
		return a.identifyServer(ctx, target.Scheme+"://"+target.Host, s)
	}
	return false
}

// OpenPart verifies identity before sending the server token. Only a part key
// previously selected from metadata is accepted. If the server (or a 302 direct-link
// proxy in front of it) responds with a valid HTTP(S) redirect, the sanitized
// redirect response is returned so the player can stream directly from the target CDN
// without forwarding X-Plex-Token across origins.
func (a API) OpenPart(ctx context.Context, s Server, part, method, byteRange, userAgent string) (*http.Response, error) {
	if s.AccessToken == "" || s.ClientIdentifier == "" {
		return nil, ErrUnauthorized
	}
	if !partPath.MatchString(part) || strings.Contains(part, "..") || (method != "GET" && method != "HEAD") {
		return nil, ErrUnavailable
	}
	for _, base := range a.orderedEndpoints(s) {
		if ctx.Err() != nil {
			break
		}
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		curURL := base + part
		failedEndpoint := false
		for hop := 0; hop <= 1; hop++ {
			req, err := http.NewRequestWithContext(ctx, method, curURL, nil)
			if err != nil {
				failedEndpoint = true
				break
			}
			identify(req, a.id)
			if ua := strings.TrimSpace(userAgent); ua != "" {
				req.Header.Set("User-Agent", ua)
			}
			req.Header.Set("X-Plex-Token", s.AccessToken)
			if byteRange != "" {
				req.Header.Set("Range", byteRange)
			}
			client := *a.http
			client.Timeout = 0
			res, err := client.Do(req)
			if err != nil {
				if hop == 0 {
					a.verified.drop(s.ClientIdentifier, base)
				}
				failedEndpoint = true
				break
			}
			if res.StatusCode == 200 || res.StatusCode == 206 || res.StatusCode == 416 {
				return res, nil
			}
			if isRedirectStatus(res.StatusCode) {
				target, ok := resolveRedirectURL(req.URL, res.Header.Get("Location"))
				_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
				res.Body.Close()
				if !ok {
					return nil, ErrUnavailable
				}
				// Same-origin or verified HTTP->HTTPS Plex part upgrade still needs X-Plex-Token header.
				if hop == 0 && a.allowTokenRedirect(ctx, s, req.URL, target) && partPath.MatchString(target.Path) && target.RawQuery == "" {
					curURL = target.String()
					continue
				}
				res.Header = res.Header.Clone()
				res.Header.Set("Location", target.String())
				res.Body = http.NoBody
				return res, nil
			}
			res.Body.Close()
			if res.StatusCode == 401 || res.StatusCode == 403 {
				a.verified.drop(s.ClientIdentifier, base)
				return nil, ErrUnauthorized
			}
			if res.StatusCode == http.StatusNotFound {
				return nil, errNotFound
			}
			a.verified.drop(s.ClientIdentifier, base)
			failedEndpoint = true
			break
		}
		if failedEndpoint {
			continue
		}
	}
	return nil, ErrUnavailable
}

// Timeline updates the current server-side playback session.
func (a API) Timeline(ctx context.Context, s Server, key, state string, offset, duration int64) error {
	if !validKey(key) || (state != "playing" && state != "paused" && state != "stopped") || offset < 0 || duration <= 0 || offset > duration {
		return ErrUnavailable
	}
	q := url.Values{"ratingKey": {key}, "key": {"/library/metadata/" + key}, "state": {state}, "time": {strconv.FormatInt(offset, 10)}, "duration": {strconv.FormatInt(duration, 10)}, "identifier": {"com.plexapp.plugins.library"}}
	return a.writeAction(ctx, s, http.MethodGet, "timeline", q)
}

func itemFromRawDetails(d rawDetails) Item {
	d.Item.FullCredits = true
	for _, group := range d.Item.CreditGroups() {
		for j := range group {
			if !ValidImagePath(group[j].Thumb) {
				group[j].Thumb = ""
			}
		}
	}
	for _, m := range d.Media {
		info := MediaInfo{
			ID: media.FlexInt64(m.ID), Container: m.Container, VideoCodec: m.VideoCodec,
			AudioCodec: m.AudioCodec, AudioProfile: m.AudioProfile,
			Width: media.FlexInt(m.Width), Height: media.FlexInt(m.Height),
			AudioChannels: media.FlexInt(m.AudioChannels),
		}
		for _, p := range m.Part {
			if info.ApplyVideoStreams(p.Stream) {
				break
			}
		}
		d.Item.Media = append(d.Item.Media, info)
	}
	return d.Item
}

func (a API) ItemDetails(ctx context.Context, s Server, key string) (Item, error) {
	d, err := a.details(ctx, s, key, "")
	if err != nil {
		return Item{}, err
	}
	return itemFromRawDetails(d), nil
}

// FullPlaybackDetails fetches full item metadata (localized credits, ratings,
// ClearLogo) AND playback streams/markers/extras in a single Plex round-trip.
func (a API) FullPlaybackDetails(ctx context.Context, s Server, key string) (Item, PlaybackDetails, error) {
	d, err := a.details(ctx, s, key, "?includeMarkers=1&includeExtras=1")
	if err != nil {
		return Item{}, PlaybackDetails{}, err
	}
	pb, err := playbackDetails(d)
	if err != nil {
		return Item{}, PlaybackDetails{}, err
	}
	return itemFromRawDetails(d), pb, nil
}

var imagePath = regexp.MustCompile(`^/(library/(metadata|collections)/[0-9]+/(thumb|art|banner|clearLogo|composite)/[0-9]+(\?(width=[0-9]+&height=[0-9]+|height=[0-9]+&width=[0-9]+))?|library/people/[0-9]+/thumb/[0-9]+|:/resources/[A-Za-z0-9._~-]+)$`)

var cdnImagePath = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)

func ValidImagePath(p string) bool {
	if imagePath.MatchString(p) && !strings.Contains(p, "..") {
		return true
	}
	u, err := url.Parse(p)
	return err == nil && u.Scheme == "https" && u.Host == "metadata-static.plex.tv" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && len(p) <= 2048 && !strings.Contains(u.Path, "..") && cdnImagePath.MatchString(u.Path)
}

func (a API) OpenImage(ctx context.Context, s Server, image, method string) (*http.Response, error) {
	if !ValidImagePath(image) || (method != "GET" && method != "HEAD") {
		return nil, ErrUnavailable
	}
	// Public metadata CDN assets never require or receive server credentials.
	if strings.HasPrefix(image, "https://") {
		req, err := http.NewRequestWithContext(ctx, method, image, nil)
		if err != nil {
			return nil, ErrUnavailable
		}
		req.Header.Set("Accept", "image/*")
		res, err := a.http.Do(req)
		if err != nil {
			return nil, ErrUnavailable
		}
		if res.StatusCode == 200 {
			return res, nil
		}
		res.Body.Close()
		return nil, ErrUnavailable
	}
	if s.AccessToken == "" || s.ClientIdentifier == "" {
		return nil, ErrUnauthorized
	}
	for _, base := range a.orderedEndpoints(s) {
		if ctx.Err() != nil {
			break
		}
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, method, base+image, nil)
		if err != nil {
			continue
		}
		identify(req, a.id)
		req.Header.Set("X-Plex-Token", s.AccessToken)
		res, err := a.http.Do(req)
		if err != nil {
			a.verified.drop(s.ClientIdentifier, base)
			continue
		}
		if res.StatusCode == 200 {
			return res, nil
		}
		res.Body.Close()
		if res.StatusCode == http.StatusNotFound {
			return nil, errNotFound
		}
		if res.StatusCode == 401 || res.StatusCode == 403 {
			a.verified.drop(s.ClientIdentifier, base)
			return nil, ErrUnauthorized
		}
		a.verified.drop(s.ClientIdentifier, base)
	}
	return nil, ErrUnavailable
}

var subtitlePath = regexp.MustCompile(`^/library/streams/[0-9]+(?:\.[A-Za-z0-9]+)?$`)

func externalSubtitleExt(codec string) string {
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "srt", "subrip":
		return "srt"
	case "ass":
		return "ass"
	case "ssa":
		return "ssa"
	case "vtt", "webvtt":
		return "vtt"
	case "sup", "pgs", "hdmv_pgs_subtitle":
		return "sup"
	case "sub":
		return "sub"
	case "smi", "sami":
		return "smi"
	default:
		return ""
	}
}

func (a API) OpenSubtitle(ctx context.Context, s Server, subtitle, method string) (*http.Response, error) {
	if s.AccessToken == "" || s.ClientIdentifier == "" {
		return nil, ErrUnauthorized
	}
	if !subtitlePath.MatchString(subtitle) || (method != "GET" && method != "HEAD") {
		return nil, ErrUnavailable
	}
	for _, base := range a.orderedEndpoints(s) {
		if ctx.Err() != nil {
			break
		}
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		curURL := base + subtitle
		curMethod := method
		sendToken := true
		failedEndpoint := false
		for hop := 0; hop <= 3; hop++ {
			req, err := http.NewRequestWithContext(ctx, curMethod, curURL, nil)
			if err != nil {
				failedEndpoint = true
				break
			}
			if sendToken {
				identify(req, a.id)
				req.Header.Set("X-Plex-Token", s.AccessToken)
			}
			res, err := a.http.Do(req)
			if err != nil {
				if hop == 0 {
					a.verified.drop(s.ClientIdentifier, base)
				}
				failedEndpoint = true
				break
			}
			if res.StatusCode == 200 {
				return res, nil
			}
			if isRedirectStatus(res.StatusCode) && hop < 3 {
				target, ok := resolveRedirectURL(req.URL, res.Header.Get("Location"))
				_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
				res.Body.Close()
				if !ok {
					return nil, ErrUnavailable
				}
				if res.StatusCode == http.StatusSeeOther && curMethod != "HEAD" {
					curMethod = "GET"
				}
				// Never leak X-Plex-Token or X-Plex-* headers across unverified origins or HTTPS->HTTP downgrades.
				if sendToken && !a.allowTokenRedirect(ctx, s, req.URL, target) {
					sendToken = false
				}
				curURL = target.String()
				continue
			}
			res.Body.Close()
			if hop == 0 && (res.StatusCode == 401 || res.StatusCode == 403) {
				a.verified.drop(s.ClientIdentifier, base)
				return nil, ErrUnauthorized
			}
			if res.StatusCode == http.StatusNotFound {
				return nil, errNotFound
			}
			if hop == 0 {
				a.verified.drop(s.ClientIdentifier, base)
			}
			return nil, ErrUnavailable
		}
		if failedEndpoint {
			continue
		}
	}
	return nil, ErrUnavailable
}

// SelectPlayback resolves a version and its subtitles from one metadata response.
// Empty version prepares playback only when no version or resume prompt is needed.
func (a API) SelectPlayback(ctx context.Context, s Server, key, version string) (PlaybackDetails, string, []Subtitle, error) {
	d, err := a.details(ctx, s, key, "?includeMarkers=1")
	if err != nil {
		return PlaybackDetails{}, "", nil, err
	}
	info, err := playbackDetails(d)
	if err != nil {
		return info, "", nil, err
	}
	if version == "" {
		if len(info.Versions) != 1 || info.ViewOffset > 0 {
			return info, "", nil, nil
		}
		version = info.Versions[0].ID
	}
	id, err := strconv.ParseInt(version, 10, 64)
	if err != nil || id <= 0 {
		return info, "", nil, media.ErrUnsupported
	}
	for _, m := range d.Media {
		if m.ID == id && len(m.Part) == 1 && partPath.MatchString(m.Part[0].Key) && !strings.Contains(m.Part[0].Key, "..") {
			var subtitles []Subtitle
			for _, track := range m.Part[0].Stream {
				ext := externalSubtitleExt(track.Codec)
				if track.StreamType != 3 || ext == "" || !subtitlePath.MatchString(track.Key) {
					continue
				}
				subtitles = append(subtitles, Subtitle{Path: track.Key, Extension: ext, Language: track.LanguageCode, Forced: track.Forced})
			}
			return info, m.Part[0].Key, subtitles, nil
		}
	}
	return info, "", nil, media.ErrUnsupported
}

// MarkWatched updates Plex only after validating the server's identity.
func (a API) MarkWatched(ctx context.Context, s Server, key string, watched bool) error {
	if !validKey(key) {
		return ErrUnavailable
	}
	action := "unscrobble"
	if watched {
		action = "scrobble"
	}
	q := url.Values{"key": {key}, "identifier": {"com.plexapp.plugins.library"}}
	return a.writeAction(ctx, s, http.MethodPut, action, q)
}

// SetRating changes a user's Plex rating. -1 clears it, otherwise Plex uses 0–10.
func (a API) SetRating(ctx context.Context, s Server, key string, rating int) error {
	if !validKey(key) || rating < -1 || rating > 10 {
		return ErrUnavailable
	}
	q := url.Values{"key": {key}, "identifier": {"com.plexapp.plugins.library"}, "rating": {strconv.Itoa(rating)}}
	return a.writeAction(ctx, s, http.MethodPut, "rate", q)
}

// Try alternate endpoints only during identity checks. Once dispatched,
// even a failed response can mean the server applied the change.
func (a API) writeAction(ctx context.Context, s Server, method, action string, q url.Values) error {
	if s.AccessToken == "" || s.ClientIdentifier == "" {
		return ErrUnauthorized
	}
	for _, base := range a.orderedEndpoints(s) {
		if ctx.Err() != nil {
			break
		}
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, method, base+"/:/"+action+"?"+q.Encode(), nil)
		if err != nil {
			return ErrUnavailable
		}
		identify(req, a.id)
		req.Header.Set("X-Plex-Token", s.AccessToken)
		res, err := a.http.Do(req)
		if err != nil {
			a.verified.drop(s.ClientIdentifier, base)
			return ErrUnavailable
		}
		res.Body.Close()
		if res.StatusCode/100 == 2 {
			return nil
		}
		if res.StatusCode == 401 || res.StatusCode == 403 {
			a.verified.drop(s.ClientIdentifier, base)
			return ErrUnauthorized
		}
		return ErrUnavailable
	}
	return ErrUnavailable
}
