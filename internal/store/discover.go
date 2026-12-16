package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hash/fnv"
	"sort"
	"strings"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

// ClearLogos fetches ClearLogo artwork paths for multiple ratingKeys in a single
// indexed query (eliminating per-item N+1 DB lookups in player.decorate).
func (s *Store) ClearLogos(ctx context.Context, scope, server string, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	if scope == "" || server == "" || len(keys) == 0 {
		return out, nil
	}
	unique := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k != "" && !seen[k] {
			seen[k] = true
			unique = append(unique, k)
		}
	}
	if len(unique) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(unique)+2)
	args = append(args, scope, server)
	for _, k := range unique {
		args = append(args, k)
	}
	rows, err := s.read.QueryContext(ctx, `SELECT i.rating_key, coalesce(json_extract(i.data,'$.clearLogo'),'')
 FROM items i JOIN lists l USING(scope,server,kind,key,generation)
 WHERE i.scope=? AND i.server=? AND i.rating_key IN (?`+strings.Repeat(",?", len(unique)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rk, logo string
		if err = rows.Scan(&rk, &logo); err != nil {
			return nil, err
		}
		if _, exists := out[rk]; !exists || logo != "" {
			out[rk] = logo
		}
	}
	return out, rows.Err()
}

// CollectionItems returns titles belonging to the same franchise collection tag
// across synced libraries, sorted chronologically by year.
func (s *Store) CollectionItems(ctx context.Context, scope, server, kind, collection, excludeKey string, limit int) (media.Page, error) {
	if scope == "" || server == "" || collection == "" || limit < 1 || limit > media.PageSize {
		return media.Page{}, ErrMissing
	}
	if kind != "movie" && kind != "show" {
		return media.Page{}, ErrMissing
	}
	needle, err := json.Marshal(collection)
	if err != nil {
		return media.Page{}, err
	}
	rows, err := s.read.QueryContext(ctx, `SELECT i.data FROM lists l
 JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences p USING(scope,server)
 CROSS JOIN items i USING(scope,server,kind,key,generation)
 WHERE l.scope=? AND l.server=? AND l.kind=?
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=l.section AND lib.value->>'type'=l.kind)
 AND (p.selection IS NULL OR p.selection='null' OR l.section IN (SELECT value FROM json_each(p.selection)))
 AND instr(i.data,?)>0
 AND EXISTS (SELECT 1 FROM json_each(i.data,'$.Collection') col WHERE col.value->>'tag'=?)
 AND i.rating_key<>?
 GROUP BY i.rating_key
 ORDER BY coalesce(json_extract(i.data,'$.year'),0) ASC, i.position ASC
 LIMIT ?`, scope, server, kind, string(needle), collection, excludeKey, limit)
	if err != nil {
		return media.Page{}, err
	}
	defer rows.Close()
	page := media.Page{Title: collection, Items: []media.Item{}, Size: limit}
	for rows.Next() {
		var raw []byte
		var item media.Item
		if err = rows.Scan(&raw); err != nil {
			return media.Page{}, err
		}
		if err = json.Unmarshal(raw, &item); err != nil {
			return media.Page{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

// RandomItem picks a random unwatched item matching the active library/filter
// query ("Surprise Me" / 随便看).
func (s *Store) RandomItem(ctx context.Context, l List, q media.Query) (media.Item, error) {
	if !valid(l) || q.Kind != l.Kind || q.Key != l.Key || q.Genre != "" {
		return media.Item{}, ErrMissing
	}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return media.Item{}, err
	}
	defer tx.Rollback()
	var gen string
	if err = tx.QueryRowContext(ctx, `SELECT generation FROM lists WHERE scope=? AND server=? AND kind=? AND key=?`, l.Scope, l.Server, l.Kind, l.Key).Scan(&gen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return media.Item{}, ErrMissing
		}
		return media.Item{}, err
	}
	if q.Filter == "" {
		q.Filter = "unwatched"
	}
	where, args, _ := buildQueryParts(l, gen, q)
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT data FROM items WHERE `+where+` ORDER BY RANDOM() LIMIT 1`, args...).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return media.Item{}, ErrMissing
	}
	if err != nil {
		return media.Item{}, err
	}
	var item media.Item
	if err = json.Unmarshal(raw, &item); err != nil {
		return media.Item{}, err
	}
	return item, nil
}

// CuratedHub serves local zero-latency discovery shelves for the Home screen
// (currently "top_unwatched": high-rated unwatched movies shuffled deterministically
// by a daily seed so Home stays fresh without jumping between scrolls).
func (s *Store) CuratedHub(ctx context.Context, scope, server, hub string, seed int64, start, size int) (media.Page, error) {
	if scope == "" || server == "" || start < 0 || size < 1 || size > media.PageSize {
		return media.Page{}, ErrMissing
	}
	if hub != "top_unwatched" {
		return media.Page{}, ErrMissing
	}
	rows, err := s.read.QueryContext(ctx, `SELECT i.rating_key, i.data FROM lists l
 JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences p USING(scope,server)
 CROSS JOIN items i USING(scope,server,kind,key,generation)
 WHERE l.scope=? AND l.server=? AND l.kind='movie'
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=l.section AND lib.value->>'type'=l.kind)
 AND (p.selection IS NULL OR p.selection='null' OR l.section IN (SELECT value FROM json_each(p.selection)))
 AND coalesce(json_extract(i.data,'$.viewCount'),0)=0
 AND coalesce(json_extract(i.data,'$.viewOffset'),0)=0
 AND max(coalesce(json_extract(i.data,'$.audienceRating'),0), coalesce(json_extract(i.data,'$.rating'),0))>=7.5
 GROUP BY i.rating_key`, scope, server)
	if err != nil {
		return media.Page{}, err
	}
	defer rows.Close()
	type pick struct {
		rank uint64
		raw  []byte
	}
	var pool []pick
	for rows.Next() {
		var rk string
		var raw []byte
		if err = rows.Scan(&rk, &raw); err != nil {
			return media.Page{}, err
		}
		h := fnv.New64a()
		var buf [8]byte
		for b := 0; b < 8; b++ {
			buf[b] = byte(seed >> (8 * b))
		}
		_, _ = h.Write(buf[:])
		_, _ = h.Write([]byte(rk))
		pool = append(pool, pick{rank: h.Sum64(), raw: append([]byte(nil), raw...)})
	}
	if err = rows.Err(); err != nil {
		return media.Page{}, err
	}
	sort.Slice(pool, func(i, j int) bool { return pool[i].rank < pool[j].rank })
	total := len(pool)
	page := media.Page{Start: start, Size: size, Total: &total, Items: []media.Item{}}
	if start >= total {
		return page, nil
	}
	end := min(start+size, total)
	for _, p := range pool[start:end] {
		var item media.Item
		if err = json.Unmarshal(p.raw, &item); err != nil {
			return media.Page{}, err
		}
		page.Items = append(page.Items, item)
	}
	if end < total {
		page.Next = end
	}
	return page, nil
}

// SearchPeople finds actors/directors in synced credit sets matching term.
func (s *Store) SearchPeople(ctx context.Context, scope, server, term string, limit int) ([]media.Person, error) {
	term = strings.TrimSpace(term)
	if scope == "" || server == "" || term == "" || limit < 1 {
		return nil, nil
	}
	low := strings.ToLower(term)
	rows, err := s.read.QueryContext(ctx, `SELECT data FROM credit_sets WHERE scope=? AND server=? AND instr(lower(data),?)>0 LIMIT 200`, scope, server, low)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type hit struct {
		person media.Person
		count  int
	}
	found := map[string]*hit{}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		var cs creditSet
		if err = json.Unmarshal(raw, &cs); err != nil {
			return nil, err
		}
		for _, group := range [][]media.Person{cs.Role, cs.Director, cs.Writer, cs.GuestStar} {
			for _, p := range group {
				if p.Tag == "" || !strings.Contains(strings.ToLower(p.Tag), low) {
					continue
				}
				id := p.Identity()
				if cur, ok := found[id]; ok {
					cur.count++
					if cur.person.Thumb == "" && p.Thumb != "" {
						cur.person.Thumb = p.Thumb
					}
				} else {
					found[id] = &hit{person: media.Person{ID: p.ID, TagKey: p.TagKey, Tag: p.Tag, Thumb: p.Thumb}, count: 1}
				}
			}
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	ranked := make([]*hit, 0, len(found))
	for _, h := range found {
		ranked = append(ranked, h)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].count != ranked[j].count {
			return ranked[i].count > ranked[j].count
		}
		return ranked[i].person.Tag < ranked[j].person.Tag
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	out := make([]media.Person, len(ranked))
	for i, h := range ranked {
		out[i] = h.person
	}
	return out, nil
}

// NextEpisode locates the episode immediately following (afterSeason, afterEpisode)
// in the same TV show across synced seasons.
func (s *Store) NextEpisode(ctx context.Context, scope, server, showKey string, afterSeason, afterEpisode int) (media.Item, error) {
	if scope == "" || server == "" || showKey == "" {
		return media.Item{}, ErrMissing
	}
	var raw []byte
	err := s.read.QueryRowContext(ctx, `SELECT e.data
 FROM lists sl
 JOIN items si ON si.scope=sl.scope AND si.server=sl.server AND si.kind=sl.kind AND si.key=sl.key AND si.generation=sl.generation
 JOIN lists el ON el.scope=sl.scope AND el.server=sl.server AND el.kind='episode' AND el.key=si.rating_key
 JOIN items e ON e.scope=el.scope AND e.server=el.server AND e.kind=el.kind AND e.key=el.key AND e.generation=el.generation
 WHERE sl.scope=? AND sl.server=? AND sl.kind='season' AND sl.key=?
 AND coalesce(json_extract(si.data,'$.index'),0)>0
 AND (
   (coalesce(json_extract(e.data,'$.parentIndex'),0)=? AND coalesce(json_extract(e.data,'$.index'),0)>?)
   OR coalesce(json_extract(e.data,'$.parentIndex'),0)>?
 )
 ORDER BY coalesce(json_extract(e.data,'$.parentIndex'),0) ASC, coalesce(json_extract(e.data,'$.index'),0) ASC
 LIMIT 1`, scope, server, showKey, afterSeason, afterEpisode, afterSeason).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return media.Item{}, ErrMissing
	}
	if err != nil {
		return media.Item{}, err
	}
	var item media.Item
	if err = json.Unmarshal(raw, &item); err != nil {
		return media.Item{}, err
	}
	return item, nil
}

// NextUpForShow returns the best episode to play when pressing Play on a TV show
// poster (prefers in-progress episode, else first unwatched non-special episode,
// else S01E01).
func (s *Store) NextUpForShow(ctx context.Context, scope, server, showKey string) (media.Item, error) {
	if scope == "" || server == "" || showKey == "" {
		return media.Item{}, ErrMissing
	}
	var raw []byte
	err := s.read.QueryRowContext(ctx, `SELECT e.data
 FROM lists sl
 JOIN items si ON si.scope=sl.scope AND si.server=sl.server AND si.kind=sl.kind AND si.key=sl.key AND si.generation=sl.generation
 JOIN lists el ON el.scope=sl.scope AND el.server=sl.server AND el.kind='episode' AND el.key=si.rating_key
 JOIN items e ON e.scope=el.scope AND e.server=el.server AND e.kind=el.kind AND e.key=el.key AND e.generation=el.generation
 WHERE sl.scope=? AND sl.server=? AND sl.kind='season' AND sl.key=?
 AND coalesce(json_extract(si.data,'$.index'),0)>0
 ORDER BY CASE
   WHEN coalesce(json_extract(e.data,'$.viewOffset'),0)>0 THEN 0
   WHEN coalesce(json_extract(e.data,'$.viewCount'),0)=0 THEN 1
   ELSE 2 END,
   CASE WHEN coalesce(json_extract(e.data,'$.viewOffset'),0)>0 THEN coalesce(json_extract(e.data,'$.lastViewedAt'),0) END DESC,
   coalesce(json_extract(e.data,'$.parentIndex'),0) ASC,
   coalesce(json_extract(e.data,'$.index'),0) ASC
 LIMIT 1`, scope, server, showKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return media.Item{}, ErrMissing
	}
	if err != nil {
		return media.Item{}, err
	}
	var item media.Item
	if err = json.Unmarshal(raw, &item); err != nil {
		return media.Item{}, err
	}
	return item, nil
}
