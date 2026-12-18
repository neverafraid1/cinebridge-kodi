package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math/big"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

// ClearLogos fetches ClearLogo artwork paths for multiple ratingKeys in a single
// indexed query directly from item_meta (falling back to credit_items only when needed).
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
	ph := "?" + strings.Repeat(",?", len(unique)-1)
	rows, err := s.read.QueryContext(ctx, `SELECT rating_key, clear_logo FROM item_meta WHERE scope=? AND server=? AND rating_key IN (`+ph+`) AND clear_logo<>''`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var rk, logo string
		if err = rows.Scan(&rk, &logo); err != nil {
			rows.Close()
			return nil, err
		}
		out[rk] = logo
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(out) == len(unique) {
		return out, nil
	}
	crows, err := s.read.QueryContext(ctx, `SELECT rating_key, coalesce(json_extract(details,'$.ClearLogo'),'') FROM credit_items WHERE scope=? AND server=? AND rating_key IN (`+ph+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer crows.Close()
	for crows.Next() {
		var rk, logo string
		if err = crows.Scan(&rk, &logo); err != nil {
			return nil, err
		}
		if out[rk] == "" && logo != "" {
			out[rk] = logo
		}
	}
	return out, crows.Err()
}

// CollectionItems returns titles belonging to the same franchise collection tag
// across synced libraries, sorted chronologically by year, using the normalized
// item_tags B-tree index (< 1ms instead of scanning full JSON blobs).
func (s *Store) CollectionItems(ctx context.Context, scope, server, kind, collection, excludeKey string, limit int) (media.Page, error) {
	if scope == "" || server == "" || collection == "" || limit < 1 || limit > media.PageSize {
		return media.Page{}, ErrMissing
	}
	if kind != "movie" && kind != "show" {
		return media.Page{}, ErrMissing
	}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return media.Page{}, err
	}
	defer tx.Rollback()
	sections, err := activeSectionsMultiTx(ctx, tx, scope, server, kind)
	if err != nil {
		return media.Page{}, err
	}
	if len(sections) == 0 {
		return media.Page{Title: collection, Items: []media.Item{}, Size: limit}, nil
	}
	secPH := strings.TrimSuffix(strings.Repeat("?,", len(sections)), ",")
	query := fmt.Sprintf(`SELECT rating_key
 FROM item_tags
 WHERE scope=? AND server=? AND kind=? AND tag_type='collection' AND tag=?
 AND section IN (%s) AND rating_key<>?
 GROUP BY rating_key
 ORDER BY MIN(year) ASC, MIN(position) ASC
 LIMIT ?`, secPH)
	args := make([]any, 0, 6+len(sections))
	args = append(args, scope, server, kind, collection)
	for _, sec := range sections {
		args = append(args, sec)
	}
	args = append(args, excludeKey, limit)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return media.Page{}, err
	}
	var keys []string
	for rows.Next() {
		var rk string
		if err = rows.Scan(&rk); err != nil {
			rows.Close()
			return media.Page{}, err
		}
		keys = append(keys, rk)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return media.Page{}, err
	}
	rows.Close()
	items, err := loadMetaCardsByKeysTx(ctx, tx, scope, server, kind, sections, keys)
	if err != nil {
		return media.Page{}, err
	}
	return media.Page{Title: collection, Items: items, Size: limit}, nil
}

// RandomItem picks a random unwatched item matching the active library/filter
// query ("Surprise Me" / 随便看) via item_meta without scanning or sorting JSON blobs.
func (s *Store) RandomItem(ctx context.Context, l List, q media.Query) (media.Item, error) {
	if !valid(l) || (l.Kind != "movie" && l.Kind != "show") || q.Kind != l.Kind || q.Key != l.Key || q.Genre != "" {
		return media.Item{}, ErrMissing
	}
	if err := s.CheckLocal(ctx, l.Scope, l.Server, l.Key, l.Kind); err != nil {
		return media.Item{}, err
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
	fromWhere, args, _ := buildMetaQueryParts(l, q)
	var total int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) `+fromWhere, args...).Scan(&total); err != nil {
		return media.Item{}, err
	}
	if total == 0 {
		return media.Item{}, ErrMissing
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(total)))
	if err != nil {
		return media.Item{}, err
	}
	var pos int
	if err = tx.QueryRowContext(ctx, `SELECT m.position `+fromWhere+` ORDER BY m.position LIMIT 1 OFFSET ?`, append(args, int(n.Int64()))...).Scan(&pos); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return media.Item{}, ErrMissing
		}
		return media.Item{}, err
	}
	var raw []byte
	if err = tx.QueryRowContext(ctx, `SELECT data FROM items WHERE scope=? AND server=? AND kind=? AND key=? AND generation=? AND position=?`, l.Scope, l.Server, l.Kind, l.Key, gen, pos).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return media.Item{}, ErrMissing
		}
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
// by a daily seed) via covering item_meta_sort_rating_v2 range seeks per section.
func (s *Store) CuratedHub(ctx context.Context, scope, server, hub string, seed int64, start, size int) (media.Page, error) {
	if scope == "" || server == "" || start < 0 || size < 1 || size > media.PageSize {
		return media.Page{}, ErrMissing
	}
	if hub != "top_unwatched" {
		return media.Page{}, ErrMissing
	}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return media.Page{}, err
	}
	defer tx.Rollback()
	sections, err := activeSectionsMultiTx(ctx, tx, scope, server, "movie")
	if err != nil {
		return media.Page{}, err
	}
	if len(sections) == 0 {
		zero := 0
		return media.Page{Start: start, Size: size, Total: &zero, Items: []media.Item{}}, nil
	}
	stmt, err := tx.PrepareContext(ctx, `SELECT rating_key
 FROM item_meta INDEXED BY item_meta_sort_rating_v2
 WHERE scope=? AND server=? AND kind='movie' AND key=? AND rating>=7.5 AND watched=0 AND in_progress=0`)
	if err != nil {
		return media.Page{}, err
	}
	defer stmt.Close()
	type pick struct {
		rank uint64
		rk   string
	}
	need := start + size
	var pool []pick
	var total int
	seen := make(map[string]struct{}, 1024)
	var seedBuf [8]byte
	for b := 0; b < 8; b++ {
		seedBuf[b] = byte(seed >> (8 * b))
	}
	for _, sec := range sections {
		rows, err := stmt.QueryContext(ctx, scope, server, sec)
		if err != nil {
			return media.Page{}, err
		}
		for rows.Next() {
			var rk string
			if err = rows.Scan(&rk); err != nil {
				rows.Close()
				return media.Page{}, err
			}
			if _, dup := seen[rk]; dup {
				continue
			}
			seen[rk] = struct{}{}
			total++
			h := fnv.New64a()
			_, _ = h.Write(seedBuf[:])
			_, _ = h.Write([]byte(rk))
			rank := h.Sum64()
			if len(pool) < need {
				pool = append(pool, pick{rank: rank, rk: rk})
				continue
			}
			maxIdx := 0
			for i := 1; i < len(pool); i++ {
				if pool[i].rank > pool[maxIdx].rank {
					maxIdx = i
				}
			}
			if rank < pool[maxIdx].rank {
				pool[maxIdx] = pick{rank: rank, rk: rk}
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return media.Page{}, err
		}
		rows.Close()
	}
	sort.Slice(pool, func(i, j int) bool { return pool[i].rank < pool[j].rank })
	page := media.Page{Start: start, Size: size, Total: &total, Items: []media.Item{}}
	if start >= len(pool) {
		return page, nil
	}
	end := min(start+size, len(pool))
	win := pool[start:end]
	keys := make([]string, len(win))
	for i, w := range win {
		keys[i] = w.rk
	}
	items, err := loadItemsByKeysTx(ctx, tx, scope, server, "movie", sections, keys)
	if err != nil {
		return media.Page{}, err
	}
	page.Items = items
	if end < total {
		page.Next = end
	}
	return page, nil
}

// SearchPeople finds actors/directors/crew in synced libraries using credit_names_fts
// (>= 3 runes) and credit_names_short_fts (< 3 runes) in < 1ms, with cold-sync
// item_tags fallback before SyncCredits has run.
func (s *Store) SearchPeople(ctx context.Context, scope, server, term string, limit int) ([]media.Person, error) {
	term = strings.TrimSpace(term)
	if scope == "" || server == "" || term == "" || limit < 1 || strings.ContainsRune(term, 0) {
		return nil, nil
	}
	low := strings.ToLower(term)
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	sections, err := activeSectionsMultiTx(ctx, tx, scope, server, "movie", "show")
	if err != nil {
		return nil, err
	}
	if len(sections) == 0 {
		return nil, nil
	}
	var rows *sql.Rows
	if utf8.RuneCountInString(low) >= 3 {
		phrase := `"` + strings.ReplaceAll(low, `"`, `""`) + `"`
		rows, err = tx.QueryContext(ctx, `SELECT n.person, n.pid, n.tag_key, n.tag, n.thumb, n.tag_low
 FROM credit_names_fts f
 CROSS JOIN credit_names n ON n.id_seq=f.rowid
 WHERE credit_names_fts MATCH ? AND n.scope=? AND n.server=?
 LIMIT 1500`, phrase, scope, server)
	} else if match := shortSearchMatch(low); match != "" {
		rows, err = tx.QueryContext(ctx, `SELECT n.person, n.pid, n.tag_key, n.tag, n.thumb, n.tag_low
 FROM credit_names_short_fts f
 CROSS JOIN credit_names n ON n.id_seq=f.rowid
 WHERE credit_names_short_fts MATCH ? AND n.scope=? AND n.server=?
 LIMIT 1500`, match, scope, server)
	}
	if err != nil {
		return nil, err
	}
	type cand struct {
		id     string
		person media.Person
		count  int
		tier   int
	}
	rankTierFromLow := func(tag, tagLow string) int {
		padded := " " + tagLow + " "
		if strings.EqualFold(tag, low) || strings.Contains(padded, " "+low+" ") {
			return 0
		}
		if strings.HasPrefix(strings.ToLower(tag), low) || strings.Contains(padded, " "+low) {
			return 1
		}
		return 2
	}
	cands := make(map[string]*cand, 64)
	var preRanked []*cand
	if rows != nil {
		for rows.Next() {
			var id, tagKey, tag, thumb, tagLow string
			var pid int64
			if err = rows.Scan(&id, &pid, &tagKey, &tag, &thumb, &tagLow); err != nil {
				rows.Close()
				return nil, err
			}
			if _, ok := cands[id]; ok {
				continue
			}
			c := &cand{
				id:     id,
				person: media.Person{ID: media.FlexInt64(pid), TagKey: tagKey, Tag: tag, Thumb: thumb},
				tier:   rankTierFromLow(tag, tagLow),
			}
			cands[id] = c
			preRanked = append(preRanked, c)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	secPH := strings.TrimSuffix(strings.Repeat("?,", len(sections)), ",")
	if len(preRanked) > 0 {
		// Pre-sort by match tier (exact token -> prefix -> substring) and shorter
		// name BEFORE joining credit_people x credit_items so large 200k-credit
		// libraries only count works for the top candidates instead of 2,000 rows.
		sort.Slice(preRanked, func(i, j int) bool {
			if preRanked[i].tier != preRanked[j].tier {
				return preRanked[i].tier < preRanked[j].tier
			}
			if len(preRanked[i].person.Tag) != len(preRanked[j].person.Tag) {
				return len(preRanked[i].person.Tag) < len(preRanked[j].person.Tag)
			}
			return preRanked[i].person.Tag < preRanked[j].person.Tag
		})
		maxEval := max(limit*4, 48)
		if len(preRanked) > maxEval {
			preRanked = preRanked[:maxEval]
		}
		idPH := strings.TrimSuffix(strings.Repeat("?,", len(preRanked)), ",")
		args := make([]any, 0, 4+len(preRanked)+len(sections))
		args = append(args, scope, server)
		for _, c := range preRanked {
			args = append(args, c.id)
		}
		args = append(args, scope, server)
		for _, sec := range sections {
			args = append(args, sec)
		}
		crows, err := tx.QueryContext(ctx, fmt.Sprintf(`WITH pw AS (
 SELECT p.person, ci.work
 FROM credit_people p
 CROSS JOIN credit_items ci INDEXED BY credits_by_cast
   ON ci.scope=p.scope AND ci.server=p.server AND ci.digest=p.digest
 WHERE p.scope=? AND p.server=? AND p.person IN (%s)
 GROUP BY p.person, ci.work
)
SELECT pw.person, COUNT(DISTINCT m.rating_key)
FROM pw
CROSS JOIN item_meta m ON m.scope=? AND m.server=? AND m.rating_key=pw.work
WHERE m.section IN (%s)
GROUP BY pw.person`, idPH, secPH), args...)
		if err != nil {
			return nil, err
		}
		for crows.Next() {
			var id string
			var cnt int
			if err = crows.Scan(&id, &cnt); err != nil {
				crows.Close()
				return nil, err
			}
			if c, ok := cands[id]; ok {
				c.count = cnt
			}
		}
		if err = crows.Err(); err != nil {
			crows.Close()
			return nil, err
		}
		crows.Close()
	} else {
		// Only run cold-sync item_tags fallback when credit_names has not yet been
		// populated for this server; otherwise 0 FTS hits genuinely means 0 matches!
		var hasCredits int
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credit_names WHERE scope=? AND server=? LIMIT 1)`, scope, server).Scan(&hasCredits); err != nil {
			return nil, err
		}
		if hasCredits == 0 {
			tArgs := make([]any, 0, 3+len(sections))
			tArgs = append(tArgs, scope, server)
			for _, sec := range sections {
				tArgs = append(tArgs, sec)
			}
			tArgs = append(tArgs, low)
			trows, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT tag, COUNT(DISTINCT rating_key)
 FROM item_tags
 WHERE scope=? AND server=? AND kind IN ('movie','show') AND section IN (%s)
 AND tag_type IN ('director','actor') AND instr(lower(tag),?)>0
 GROUP BY tag LIMIT 200`, secPH), tArgs...)
			if err != nil {
				return nil, err
			}
			for trows.Next() {
				var tag string
				var cnt int
				if err = trows.Scan(&tag, &cnt); err != nil {
					trows.Close()
					return nil, err
				}
				p := media.Person{Tag: tag}
				id := p.Identity()
				cands[id] = &cand{id: id, person: p, count: cnt, tier: rankTierFromLow(tag, personSearchLow(tag))}
			}
			if err = trows.Err(); err != nil {
				trows.Close()
				return nil, err
			}
			trows.Close()
			if len(cands) == 0 {
				pArgs := make([]any, 0, 2+len(sections))
				pArgs = append(pArgs, scope, server)
				for _, sec := range sections {
					pArgs = append(pArgs, sec)
				}
				prows, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT tag, COUNT(DISTINCT rating_key)
 FROM item_tags
 WHERE scope=? AND server=? AND kind IN ('movie','show') AND section IN (%s)
 AND tag_type IN ('director','actor')
 GROUP BY tag`, secPH), pArgs...)
				if err != nil {
					return nil, err
				}
				for prows.Next() {
					var tag string
					var cnt int
					if err = prows.Scan(&tag, &cnt); err != nil {
						prows.Close()
						return nil, err
					}
					pLow := personSearchLow(tag)
					if strings.Contains(pLow, low) {
						p := media.Person{Tag: tag}
						id := p.Identity()
						cands[id] = &cand{id: id, person: p, count: cnt, tier: rankTierFromLow(tag, pLow)}
					}
				}
				if err = prows.Err(); err != nil {
					prows.Close()
					return nil, err
				}
				prows.Close()
			}
		}
	}
	ranked := make([]*cand, 0, len(cands))
	for _, c := range cands {
		if c.count > 0 {
			ranked = append(ranked, c)
		}
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].tier != ranked[j].tier {
			return ranked[i].tier < ranked[j].tier
		}
		if ranked[i].count != ranked[j].count {
			return ranked[i].count > ranked[j].count
		}
		return ranked[i].person.Tag < ranked[j].person.Tag
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	out := make([]media.Person, len(ranked))
	for i, c := range ranked {
		out[i] = c.person
	}
	return out, nil
}

// HasLocalCatalogue reports whether at least one selected movie/show library is synced locally.
func (s *Store) HasLocalCatalogue(ctx context.Context, scope, server string) (bool, error) {
	if scope == "" || server == "" {
		return false, nil
	}
	var one int
	err := s.read.QueryRowContext(ctx, `SELECT 1 FROM lists l
 JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences sp USING(scope,server)
 WHERE l.scope=? AND l.server=? AND l.kind IN ('movie','show')
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=l.section AND lib.value->>'type'=l.kind)
 AND (sp.selection IS NULL OR sp.selection='null' OR l.section IN (SELECT value FROM json_each(sp.selection)))
 LIMIT 1`, scope, server).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// NextEpisode locates the episode immediately following (afterSeason, afterEpisode)
// in the same TV show across synced active libraries.
func (s *Store) NextEpisode(ctx context.Context, scope, server, showKey string, afterSeason, afterEpisode int) (media.Item, error) {
	if scope == "" || server == "" || showKey == "" {
		return media.Item{}, ErrMissing
	}
	var raw []byte
	err := s.read.QueryRowContext(ctx, `SELECT e.data
 FROM lists sl
 JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences sp USING(scope,server)
 JOIN items si ON si.scope=sl.scope AND si.server=sl.server AND si.kind=sl.kind AND si.key=sl.key AND si.generation=sl.generation
 JOIN lists el ON el.scope=sl.scope AND el.server=sl.server AND el.kind='episode' AND el.key=si.rating_key
 JOIN items e ON e.scope=el.scope AND e.server=el.server AND e.kind=el.kind AND e.key=el.key AND e.generation=el.generation
 WHERE sl.scope=? AND sl.server=? AND sl.kind='season' AND sl.key=?
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=sl.section AND lib.value->>'type'='show')
 AND (sp.selection IS NULL OR sp.selection='null' OR sl.section IN (SELECT value FROM json_each(sp.selection)))
 AND coalesce(json_extract(si.data,'$.index'),0)>0
 AND coalesce(json_extract(si.data,'$.index'),0)>=?
 AND (
   (coalesce(json_extract(e.data,'$.parentIndex'),0)=? AND coalesce(json_extract(e.data,'$.index'),0)>?)
   OR coalesce(json_extract(e.data,'$.parentIndex'),0)>?
 )
 ORDER BY coalesce(json_extract(e.data,'$.parentIndex'),0) ASC, coalesce(json_extract(e.data,'$.index'),0) ASC
 LIMIT 1`, scope, server, showKey, afterSeason, afterSeason, afterEpisode, afterSeason).Scan(&raw)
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
 JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences sp USING(scope,server)
 JOIN items si ON si.scope=sl.scope AND si.server=sl.server AND si.kind=sl.kind AND si.key=sl.key AND si.generation=sl.generation
 JOIN lists el ON el.scope=sl.scope AND el.server=sl.server AND el.kind='episode' AND el.key=si.rating_key
 JOIN items e ON e.scope=el.scope AND e.server=el.server AND e.kind=el.kind AND e.key=el.key AND e.generation=el.generation
 WHERE sl.scope=? AND sl.server=? AND sl.kind='season' AND sl.key=?
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=sl.section AND lib.value->>'type'='show')
 AND (sp.selection IS NULL OR sp.selection='null' OR sl.section IN (SELECT value FROM json_each(sp.selection)))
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
