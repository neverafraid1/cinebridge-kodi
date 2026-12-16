package plex

import (
	"context"
	"encoding/json"
	"errors"
	plexapi "github.com/cplieger/plexapi/v3"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var partPath = regexp.MustCompile(`^/library/parts/[0-9]+/[0-9]+/[A-Za-z0-9._~-]+$`)

type Stream struct {
	DisplayTitle string           `json:"displayTitle,omitempty"`
	DOVIPresent  plexapi.FlexBool `json:"DOVIPresent,omitempty"`
	DOVIProfile  plexapi.FlexInt  `json:"DOVIProfile,omitempty"`
	ColorTrc     string           `json:"colorTrc,omitempty"`
	External     bool             `json:"external,omitempty"`
	ID           int64            `json:"id"`
	StreamType   int              `json:"streamType"`
	Codec        string           `json:"codec,omitempty"`
	Language     string           `json:"language,omitempty"`
	LanguageCode string           `json:"languageCode,omitempty"`
	Title        string           `json:"title,omitempty"`
	Channels     int              `json:"channels,omitempty"`
	Selected     bool             `json:"selected,omitempty"`
	Forced       bool             `json:"forced,omitempty"`
	Key          string           `json:"key,omitempty"`
}

// Plex has emitted stream numbers as both numbers and numeric strings.
func (s *Stream) UnmarshalJSON(b []byte) error {
	type plain Stream
	var wire struct {
		*plain
		ID         plexapi.FlexInt64 `json:"id"`
		StreamType plexapi.FlexInt   `json:"streamType"`
		Channels   plexapi.FlexInt   `json:"channels"`
		Selected   plexapi.FlexBool  `json:"selected"`
		Forced     plexapi.FlexBool  `json:"forced"`
	}
	wire.plain = (*plain)(s)
	if err := json.Unmarshal(b, &wire); err != nil {
		return err
	}
	s.ID = int64(wire.ID)
	s.StreamType = int(wire.StreamType)
	s.Channels = int(wire.Channels)
	s.Selected = wire.Selected.Bool()
	s.Forced = wire.Forced.Bool()
	return nil
}

type Version struct {
	ID         int64    `json:"id"`
	Container  string   `json:"container,omitempty"`
	VideoCodec string   `json:"videoCodec,omitempty"`
	AudioCodec string   `json:"audioCodec,omitempty"`
	Width      int      `json:"width,omitempty"`
	Height     int      `json:"height,omitempty"`
	Bitrate    int      `json:"bitrate,omitempty"`
	Streams    []Stream `json:"streams,omitempty"`
}
type PlaybackDetails struct {
	RatingKey    string    `json:"ratingKey"`
	Type         string    `json:"type"`
	Title        string    `json:"title"`
	Duration     int64     `json:"duration"`
	ViewOffset   int64     `json:"viewOffset,omitempty"`
	ViewCount    int       `json:"viewCount,omitempty"`
	LastViewedAt int64     `json:"lastViewedAt,omitempty"`
	Versions     []Version `json:"versions"`
}
type rawPart struct {
	Key    string
	Stream []Stream
}
type rawVersion struct {
	ID                                    int64
	Container, VideoCodec, AudioCodec     string
	Width, Height, Bitrate, AudioChannels int
	Part                                  []rawPart
}

func (m *rawVersion) UnmarshalJSON(b []byte) error {
	type plain rawVersion
	var wire struct {
		*plain
		ID            plexapi.FlexInt64 `json:"id"`
		Width         plexapi.FlexInt   `json:"width"`
		Height        plexapi.FlexInt   `json:"height"`
		Bitrate       plexapi.FlexInt   `json:"bitrate"`
		AudioChannels plexapi.FlexInt   `json:"audioChannels"`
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

type rawDetails struct {
	Item
	Media []rawVersion
}

func (a API) identifyServer(ctx context.Context, base string, s Server) bool {
	attempt, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	var v struct {
		MediaContainer struct{ MachineIdentifier string }
	}
	_, err := a.get(attempt, base+"/identity", "", &v, nil)
	return err == nil && v.MediaContainer.MachineIdentifier == s.ClientIdentifier
}

func (a API) details(ctx context.Context, s Server, key string) (rawDetails, error) {
	if !validKey(key) || s.AccessToken == "" || s.ClientIdentifier == "" {
		return rawDetails{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	for _, base := range endpoints(s) {
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		var v struct {
			MediaContainer *struct{ Metadata []rawDetails }
		}
		_, err := a.get(ctx, base+"/library/metadata/"+key, s.AccessToken, &v, nil)
		if err != nil || v.MediaContainer == nil || len(v.MediaContainer.Metadata) != 1 {
			continue
		}
		item := v.MediaContainer.Metadata[0]
		if item.RatingKey != key || (item.Type != "movie" && item.Type != "episode" && item.Type != "show" && item.Type != "season") {
			return rawDetails{}, ErrUnavailable
		}
		return item, nil
	}
	return rawDetails{}, ErrUnavailable
}

func (a API) PlaybackDetails(ctx context.Context, s Server, key string) (PlaybackDetails, error) {
	d, err := a.details(ctx, s, key)
	if err != nil {
		return PlaybackDetails{}, err
	}
	return playbackDetails(d)
}
func playbackDetails(d rawDetails) (PlaybackDetails, error) {
	if d.Type != "movie" && d.Type != "episode" {
		return PlaybackDetails{}, ErrUnavailable
	}
	result := PlaybackDetails{RatingKey: d.RatingKey, Type: d.Type, Title: d.Title, Duration: d.Duration, ViewOffset: d.ViewOffset, ViewCount: d.ViewCount, LastViewedAt: d.LastViewedAt, Versions: []Version{}}
	for _, m := range d.Media {
		if m.ID <= 0 || len(m.Part) != 1 || !partPath.MatchString(m.Part[0].Key) || strings.Contains(m.Part[0].Key, "..") {
			continue
		}
		streams := append([]Stream(nil), m.Part[0].Stream...)
		for i := range streams {
			streams[i].External = streams[i].Key != ""
			if streams[i].External && streams[i].StreamType == 3 {
				switch strings.ToLower(streams[i].Codec) {
				case "srt", "ass", "ssa", "vtt":
					if !subtitlePath.MatchString(streams[i].Key) {
						streams[i].StreamType = 0
					}
				default:
					streams[i].StreamType = 0
				}
			}
			streams[i].Key = ""
		}
		result.Versions = append(result.Versions, Version{ID: m.ID, Container: m.Container, VideoCodec: m.VideoCodec, AudioCodec: m.AudioCodec, Width: m.Width, Height: m.Height, Bitrate: m.Bitrate, Streams: streams})
	}
	return result, nil
}

func (a API) Part(ctx context.Context, s Server, key string, id int64) (string, error) {
	d, err := a.details(ctx, s, key)
	if err != nil {
		return "", err
	}
	if d.Type != "movie" && d.Type != "episode" {
		return "", ErrUnavailable
	}
	for _, m := range d.Media {
		if m.ID == id && len(m.Part) == 1 && partPath.MatchString(m.Part[0].Key) && !strings.Contains(m.Part[0].Key, "..") {
			return m.Part[0].Key, nil
		}
	}
	return "", errors.New("unsupported media version")
}

// OpenPart verifies identity before sending the server token. Only a part key
// previously selected from metadata is accepted; redirects are never followed.
func (a API) OpenPart(ctx context.Context, s Server, part, method, byteRange string) (*http.Response, error) {
	if s.AccessToken == "" || s.ClientIdentifier == "" || !partPath.MatchString(part) || strings.Contains(part, "..") || (method != "GET" && method != "HEAD") {
		return nil, ErrUnavailable
	}
	for _, base := range endpoints(s) {
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, method, base+part, nil)
		if err != nil {
			continue
		}
		identify(req, a.id)
		req.Header.Set("X-Plex-Token", s.AccessToken)
		if byteRange != "" {
			req.Header.Set("Range", byteRange)
		}
		client := *a.http
		client.Timeout = 0
		res, err := client.Do(req)
		if err != nil {
			continue
		}
		if res.StatusCode == 200 || res.StatusCode == 206 || res.StatusCode == 416 {
			return res, nil
		}
		res.Body.Close()
	}
	return nil, ErrUnavailable
}

func Extension(part string) string {
	ext := strings.ToLower(path.Ext(part))
	if len(ext) > 10 || !regexp.MustCompile(`^\.[a-z0-9]+$`).MatchString(ext) {
		return ""
	}
	return ext
}

// Timeline updates the current server-side playback session.
func (a API) Timeline(ctx context.Context, s Server, key, state string, offset, duration int64) error {
	if !validKey(key) || (state != "playing" && state != "paused" && state != "stopped") || offset < 0 || duration <= 0 || offset > duration {
		return ErrUnavailable
	}
	q := url.Values{"ratingKey": {key}, "key": {"/library/metadata/" + key}, "state": {state}, "time": {strconv.FormatInt(offset, 10)}, "duration": {strconv.FormatInt(duration, 10)}, "identifier": {"com.plexapp.plugins.library"}}
	return a.writeAction(ctx, s, http.MethodGet, "timeline", q)
}

func (a API) ItemDetails(ctx context.Context, s Server, key string) (Item, error) {
	d, err := a.details(ctx, s, key)
	for _, media := range d.Media {
		d.Item.Media = append(d.Item.Media, MediaInfo{ID: plexapi.FlexInt64(media.ID), Container: media.Container, VideoCodec: media.VideoCodec,
			AudioCodec: media.AudioCodec, Width: plexapi.FlexInt(media.Width), Height: plexapi.FlexInt(media.Height),
			AudioChannels: plexapi.FlexInt(media.AudioChannels)})
		d.Item.Media[len(d.Item.Media)-1].readVideo(media.Part)
	}
	return d.Item, err
}

var imagePath = regexp.MustCompile(`^/(library/metadata/[0-9]+/(thumb|art|banner)/[0-9]+|library/people/[0-9]+/thumb/[0-9]+|playlists/[0-9]+/composite/[0-9]+|:/resources/[A-Za-z0-9._~-]+)$`)

var cdnImagePath = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)

func ValidImagePath(p string) bool {
	if imagePath.MatchString(p) && !strings.Contains(p, "..") {
		return true
	}
	u, err := url.Parse(p)
	return err == nil && u.Scheme == "https" && u.Host == "metadata-static.plex.tv" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && len(p) <= 2048 && !strings.Contains(u.Path, "..") && cdnImagePath.MatchString(u.Path)
}
func (a API) OpenImage(ctx context.Context, s Server, image, method string) (*http.Response, error) {
	if s.AccessToken == "" || !ValidImagePath(image) || (method != "GET" && method != "HEAD") {
		return nil, ErrUnavailable
	}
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
	for _, base := range endpoints(s) {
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
			return nil, ErrUnauthorized
		}
	}
	return nil, ErrUnavailable
}

type Subtitle struct {
	Path, Extension, Language string
	Forced                    bool
}

var subtitlePath = regexp.MustCompile(`^/library/streams/[0-9]+(?:\.[A-Za-z0-9]+)?$`)

func (a API) Subtitles(ctx context.Context, s Server, key string, id int64) ([]Subtitle, error) {
	d, err := a.details(ctx, s, key)
	if err != nil {
		return nil, err
	}
	for _, m := range d.Media {
		if m.ID == id && len(m.Part) == 1 {
			var result []Subtitle
			for _, track := range m.Part[0].Stream {
				ext := strings.ToLower(track.Codec)
				if track.StreamType != 3 || !subtitlePath.MatchString(track.Key) {
					continue
				}
				switch ext {
				case "srt", "ass", "ssa", "vtt":
					result = append(result, Subtitle{Path: track.Key, Extension: ext, Language: track.LanguageCode, Forced: track.Forced})
				}
			}
			return result, nil
		}
	}
	return nil, ErrUnavailable
}
func (a API) OpenSubtitle(ctx context.Context, s Server, subtitle, method string) (*http.Response, error) {
	if s.AccessToken == "" || !subtitlePath.MatchString(subtitle) || (method != "GET" && method != "HEAD") {
		return nil, ErrUnavailable
	}
	for _, base := range endpoints(s) {
		if !a.identifyServer(ctx, base, s) {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, method, base+subtitle, nil)
		if err != nil {
			continue
		}
		identify(req, a.id)
		req.Header.Set("X-Plex-Token", s.AccessToken)
		res, err := a.http.Do(req)
		if err != nil {
			continue
		}
		if res.StatusCode == 200 {
			return res, nil
		}
		res.Body.Close()
	}
	return nil, ErrUnavailable
}

// SelectPlayback resolves a version and its subtitles from one metadata response.
// ID zero prepares playback only when no version or resume prompt is needed.
func (a API) SelectPlayback(ctx context.Context, s Server, key string, id int64) (PlaybackDetails, string, []Subtitle, error) {
	d, err := a.details(ctx, s, key)
	if err != nil {
		return PlaybackDetails{}, "", nil, err
	}
	info, err := playbackDetails(d)
	if err != nil {
		return info, "", nil, err
	}
	if id == 0 {
		if len(info.Versions) != 1 || info.ViewOffset > 0 {
			return info, "", nil, nil
		}
		id = info.Versions[0].ID
	}
	for _, m := range d.Media {
		if m.ID == id && len(m.Part) == 1 && partPath.MatchString(m.Part[0].Key) && !strings.Contains(m.Part[0].Key, "..") {
			var subtitles []Subtitle
			for _, track := range m.Part[0].Stream {
				ext := strings.ToLower(track.Codec)
				if track.StreamType != 3 || !subtitlePath.MatchString(track.Key) {
					continue
				}
				switch ext {
				case "srt", "ass", "ssa", "vtt":
					subtitles = append(subtitles, Subtitle{Path: track.Key, Extension: ext, Language: track.LanguageCode, Forced: track.Forced})
				}
			}
			return info, m.Part[0].Key, subtitles, nil
		}
	}
	return info, "", nil, ErrUnavailable
}

// MarkWatched updates Plex only after validating the server's identity.
func (a API) MarkWatched(ctx context.Context, s Server, key string, watched bool) error {
	if !validKey(key) || s.AccessToken == "" || s.ClientIdentifier == "" {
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
	if !validKey(key) || s.AccessToken == "" || s.ClientIdentifier == "" || rating < -1 || rating > 10 {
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
	for _, base := range endpoints(s) {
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
			return ErrUnavailable
		}
		res.Body.Close()
		if res.StatusCode/100 == 2 {
			return nil
		}
		return ErrUnavailable
	}
	return ErrUnavailable
}
