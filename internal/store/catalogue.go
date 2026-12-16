package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

// Only display metadata is persisted here. Server credentials never enter SQLite.
func (s *Store) SaveLibraries(ctx context.Context, scope, server, name string, sections []media.Section) error {
	if scope == "" || server == "" {
		return ErrMissing
	}
	data, err := json.Marshal(sections)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO catalogue VALUES(?,?,?,?) ON CONFLICT(scope,server) DO UPDATE SET name=excluded.name,sections=excluded.sections", scope, server, name, data)
	return err
}
func (s *Store) Libraries(ctx context.Context, scope, server string) (string, []media.Section, error) {
	var raw []byte
	var name string
	err := s.read.QueryRowContext(ctx, "SELECT name,sections FROM catalogue WHERE scope=? AND server=?", scope, server).Scan(&name, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrMissing
	}
	if err != nil {
		return "", nil, err
	}
	var sections []media.Section
	err = json.Unmarshal(raw, &sections)
	return name, sections, err
}

// Only ErrMissing permits an online lookup. Surface local read failures.
func (s *Store) CheckLocal(ctx context.Context, scope, server, section, kind string) error {
	if scope == "" || server == "" || section == "" {
		return ErrMissing
	}
	selected, _, err := s.Selection(ctx, scope, server)
	if err != nil {
		return err
	}
	if !selected.Includes(section) {
		return ErrMissing
	}
	_, sections, err := s.Libraries(ctx, scope, server)
	// Older snapshots may predate the section catalogue.
	if errors.Is(err, ErrMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, lib := range sections {
		if lib.Key == section && ((lib.Type == "movie" && kind == "movie") || (lib.Type == "show" && (kind == "show" || kind == "season" || kind == "episode"))) {
			return nil
		}
	}
	return ErrMissing
}

func (s *Store) Item(ctx context.Context, scope, server, key string) (media.Item, error) {
	var data []byte
	var section, kind string
	err := s.read.QueryRowContext(ctx, `SELECT i.data,l.section,l.kind FROM items i JOIN lists l USING(scope,server,kind,key,generation)
 WHERE i.scope=? AND i.server=? AND i.rating_key=? LIMIT 1`, scope, server, key).Scan(&data, &section, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return media.Item{}, ErrMissing
	}
	if err != nil {
		return media.Item{}, err
	}
	if err = s.CheckLocal(ctx, scope, server, section, kind); err != nil {
		return media.Item{}, err
	}
	items := make([]media.Item, 1)
	if err = json.Unmarshal(data, &items[0]); err == nil {
		err = s.AttachCredits(ctx, scope, server, items)
	}
	return items[0], err
}

func buildQueryParts(l List, gen string, q media.Query) (string, []any, string) {
	args := []any{l.Scope, l.Server, l.Kind, l.Key, gen}
	where := "scope=? AND server=? AND kind=? AND key=? AND generation=?"
	if q.LocalGenre != "" {
		where += " AND EXISTS(SELECT 1 FROM json_each(items.data,'$.Genre') g WHERE json_extract(g.value,'$.tag')=?)"
		args = append(args, q.LocalGenre)
	}
	if q.Search != "" {
		where += " AND (instr(lower(json_extract(data,'$.title')),lower(?))>0 OR instr(lower(coalesce(json_extract(data,'$.originalTitle'),'')),lower(?))>0)"
		args = append(args, q.Search, q.Search)
	}
	watched := "coalesce(json_extract(data,'$.viewCount'),0)>0"
	progress := "coalesce(json_extract(data,'$.viewOffset'),0)>0"
	if q.Kind == "show" {
		watched = "(coalesce(json_extract(data,'$.leafCount'),0)>0 AND coalesce(json_extract(data,'$.viewedLeafCount'),0)>=json_extract(data,'$.leafCount'))"
		progress = "(coalesce(json_extract(data,'$.viewedLeafCount'),0)>0 AND NOT " + watched + ")"
	}
	switch q.Filter {
	case "watched":
		where += " AND " + watched
	case "unwatched":
		where += " AND NOT (" + watched + ")"
	case "progress":
		where += " AND " + progress
	case "uhd":
		where += " AND EXISTS(SELECT 1 FROM json_each(items.data,'$.Media') m WHERE coalesce(json_extract(m.value,'$.height'),0)>=2160 OR coalesce(json_extract(m.value,'$.width'),0)>=3800)"
	}
	order := map[string]string{"": "position", "title": "coalesce(nullif(json_extract(data,'$.titleSort'),''),json_extract(data,'$.title')) COLLATE NOCASE", "rating": "max(coalesce(json_extract(data,'$.audienceRating'),0), coalesce(json_extract(data,'$.rating'),0)) DESC", "year": "json_extract(data,'$.year') DESC", "recent": "json_extract(data,'$.addedAt') DESC"}[q.Sort]
	return where, args, order
}

// QueryPage keeps ordinary scrolling on the indexed position range. Only
// explicit searches/sorts scan the movie or show list (never all episodes).
func (s *Store) QueryPage(ctx context.Context, l List, q media.Query) (media.Page, error) {
	if !q.Valid() || q.Kind != l.Kind || q.Key != l.Key || q.Genre != "" {
		return media.Page{}, ErrMissing
	}
	if q.Sort == "" && q.Search == "" && q.Filter == "" && q.LocalGenre == "" {
		return s.page(ctx, l, q.Start, q.Size, q.FocusKey)
	}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return media.Page{}, err
	}
	defer tx.Rollback()
	var gen string
	if err = tx.QueryRowContext(ctx, "SELECT generation FROM lists WHERE scope=? AND server=? AND kind=? AND key=?", l.Scope, l.Server, l.Kind, l.Key).Scan(&gen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return media.Page{}, ErrMissing
		}
		return media.Page{}, err
	}
	where, args, order := buildQueryParts(l, gen, q)
	var total int
	var maxAdded int64
	if q.Sort == "recent" {
		if err = tx.QueryRowContext(ctx, "SELECT count(*), coalesce(max(coalesce(json_extract(data,'$.addedAt'),0)),0) FROM items WHERE "+where, args...).Scan(&total, &maxAdded); err != nil {
			return media.Page{}, err
		}
		if total > 0 && maxAdded == 0 {
			return media.Page{}, ErrMissing
		}
	} else {
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM items WHERE "+where, args...).Scan(&total); err != nil {
			return media.Page{}, err
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT data FROM items WHERE "+where+" ORDER BY "+order+",position LIMIT ? OFFSET ?", append(args, q.Size, q.Start)...)
	if err != nil {
		return media.Page{}, err
	}
	defer rows.Close()
	page := media.Page{Start: q.Start, Size: q.Size, Total: &total, Items: []media.Item{}}
	for rows.Next() {
		var b []byte
		var item media.Item
		if err = rows.Scan(&b); err != nil {
			return media.Page{}, err
		}
		if err = json.Unmarshal(b, &item); err != nil {
			return media.Page{}, err
		}
		page.Items = append(page.Items, item)
	}
	if q.Start+len(page.Items) < total {
		page.Next = q.Start + len(page.Items)
	}
	return page, rows.Err()
}

// JumpIndex computes first-character offsets for fast A-Z navigation in local libraries.
func (s *Store) JumpIndex(ctx context.Context, l List, q media.Query) ([]media.JumpLetter, int, error) {
	if !valid(l) || q.Kind != l.Kind || q.Key != l.Key || q.Genre != "" || (q.Sort != "" && q.Sort != "title") {
		return nil, 0, ErrMissing
	}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var gen string
	if err = tx.QueryRowContext(ctx, "SELECT generation FROM lists WHERE scope=? AND server=? AND kind=? AND key=?", l.Scope, l.Server, l.Kind, l.Key).Scan(&gen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, 0, ErrMissing
		}
		return nil, 0, err
	}
	where, args, order := buildQueryParts(l, gen, q)
	rows, err := tx.QueryContext(ctx, "SELECT coalesce(upper(substr(coalesce(nullif(json_extract(data,'$.titleSort'),''),json_extract(data,'$.title')),1,1)),'') FROM items WHERE "+where+" ORDER BY "+order+",position", args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	letters := make([]media.JumpLetter, 0, 28)
	hasAlpha := false
	offset := 0
	for rows.Next() {
		var ch string
		if err = rows.Scan(&ch); err != nil {
			return nil, 0, err
		}
		key := "#"
		if len(ch) == 1 && ch[0] >= 'A' && ch[0] <= 'Z' {
			key = ch
			hasAlpha = true
		} else if hasAlpha {
			// Distinguish trailing non-ASCII/CJK titles after Z from leading numbers.
			key = "…"
		}
		if len(letters) > 0 && letters[len(letters)-1].Key == key {
			letters[len(letters)-1].Count++
		} else {
			letters = append(letters, media.JumpLetter{Key: key, Offset: offset, Count: 1})
		}
		offset++
	}
	return letters, offset, rows.Err()
}

// A local genre is keyed by its exact display label. Plex section lists
// do not include the numeric IDs used by the online filter API.
func (s *Store) Genres(ctx context.Context, l List, start, size int) (media.Page, error) {
	if !valid(l) || start < 0 || size < 1 || size > media.PageSize {
		return media.Page{}, ErrMissing
	}
	rows, e := s.read.QueryContext(ctx, `SELECT DISTINCT json_extract(g.value,'$.tag') AS tag
 FROM lists l JOIN items i USING(scope,server,kind,key,generation),json_each(i.data,'$.Genre') g
 WHERE l.scope=? AND l.server=? AND l.kind=? AND l.key=? AND tag IS NOT NULL AND tag<>''
 ORDER BY tag COLLATE NOCASE,tag LIMIT ? OFFSET ?`, l.Scope, l.Server, l.Kind, l.Key, size+1, start)
	if e != nil {
		return media.Page{}, e
	}
	defer rows.Close()
	page := media.Page{Start: start, Size: size, Items: []media.Item{}}
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return media.Page{}, err
		}
		if len(page.Items) == size {
			page.Next = start + size
			break
		}
		page.Items = append(page.Items, media.Item{RatingKey: "local:" + tag, Type: "genre", Title: tag})
	}
	if err := rows.Err(); err != nil {
		return media.Page{}, err
	}
	if start == 0 && len(page.Items) == 0 {
		return media.Page{}, ErrMissing
	}
	return page, nil
}

// PosterPaths reads only movie and TV show covers from committed snapshots.
// No metadata for individual seasons, episodes, people or backdrops is loaded.
func (s *Store) PosterPaths(ctx context.Context, scope, server string) ([]string, error) {
	selected, _, err := s.Selection(ctx, scope, server)
	if err != nil {
		return nil, err
	}
	_, libs, err := s.Libraries(ctx, scope, server)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, lib := range libs {
		if !selected.Includes(lib.Key) || (lib.Type != "movie" && lib.Type != "show") {
			continue
		}
		rows, err := s.read.QueryContext(ctx, `SELECT COALESCE(json_extract(i.data,'$.thumb'),'') FROM lists l JOIN items i USING(scope,server,kind,key,generation)
 WHERE l.scope=? AND l.server=? AND l.kind=? AND l.key=? AND l.section=? ORDER BY i.position`, scope, server, lib.Type, lib.Key, lib.Key)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var path string
			if err = rows.Scan(&path); err != nil {
				rows.Close()
				return nil, err
			}
			if path != "" {
				paths = append(paths, path)
			}
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, err
		}
	}
	return paths, nil
}

// Filmography searches only published movie and series lists in selected
// libraries. Resolve full credits by identity, including guest and crew jobs.
func (s *Store) Filmography(ctx context.Context, scope, server, name, person string, start, size int) (media.Page, error) {
	if scope == "" || server == "" || name == "" || start < 0 || size < 1 || size > media.PageSize {
		return media.Page{}, ErrMissing
	}
	if person != "" {
		// Fast indexed path when full credits exist across synced titles; union
		// with items.data tag matches only while background SyncCredits is mid-sync.
		var hasUnsynced int
		_ = s.read.QueryRowContext(ctx, `SELECT 1 FROM lists l
 CROSS JOIN items i USING(scope,server,kind,key,generation)
 LEFT JOIN credit_items c ON c.scope=i.scope AND c.server=i.server AND c.rating_key=i.rating_key
 WHERE l.scope=? AND l.server=? AND l.kind IN ('movie','show') AND c.rating_key IS NULL LIMIT 1`, scope, server).Scan(&hasUnsynced)
		if hasUnsynced == 0 {
			return s.findTitlesByPerson(ctx, scope, server, person, start, size)
		}
		return s.findTitlesByPersonOrName(ctx, scope, server, person, name, start, size)
	}
	// Skip parsing JSON for titles that cannot match. Items are encoded by
	// json.Marshal in AppendBatch. Check all credit roles (cast & crew) on hit.
	needle, err := json.Marshal(name)
	if err != nil {
		return media.Page{}, err
	}
	match := `instr(i.data,?)>0 AND (
  EXISTS (SELECT 1 FROM json_each(i.data,'$.Role') r WHERE r.value->>'tag'=?)
  OR EXISTS (SELECT 1 FROM json_each(i.data,'$.Director') r WHERE r.value->>'tag'=?)
  OR EXISTS (SELECT 1 FROM json_each(i.data,'$.Writer') r WHERE r.value->>'tag'=?)
  OR EXISTS (SELECT 1 FROM json_each(i.data,'$.GuestStar') r WHERE r.value->>'tag'=?)
  OR EXISTS (SELECT 1 FROM json_each(i.data,'$.Producer') r WHERE r.value->>'tag'=?)
 )`
	args := []any{scope, server, needle, name, name, name, name, name}
	return s.findTitles(ctx, match, args, start, size)
}

func (s *Store) findTitlesByPerson(ctx context.Context, scope, server, person string, start, size int) (media.Page, error) {
	// CROSS JOIN forces SQLite to drive from works (typically 1-50 rows) into
	// items_rating(scope,server,rating_key) instead of scanning all items (~250x faster).
	rows, err := s.read.QueryContext(ctx, `WITH works AS (
 SELECT DISTINCT x.work AS rating_key
 FROM credit_people p CROSS JOIN credit_items x USING(scope,server,digest)
 WHERE p.scope=? AND p.server=? AND p.person=?
)
SELECT i.data FROM works w
 CROSS JOIN items i ON i.scope=? AND i.server=? AND i.rating_key=w.rating_key
 CROSS JOIN lists l USING(scope,server,kind,key,generation)
 CROSS JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences sp USING(scope,server)
 WHERE l.kind IN ('movie','show')
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=l.section AND lib.value->>'type'=l.kind)
 AND (sp.selection IS NULL OR sp.selection='null' OR l.section IN (SELECT value FROM json_each(sp.selection)))
 GROUP BY i.rating_key ORDER BY i.data->>'year' DESC, i.rating_key LIMIT ? OFFSET ?`,
		scope, server, person, scope, server, size+1, start)
	if err != nil {
		return media.Page{}, err
	}
	defer rows.Close()
	page := media.Page{Start: start, Size: size, Items: []media.Item{}}
	for rows.Next() {
		if len(page.Items) == size {
			page.Next = start + size
			break
		}
		var data []byte
		var item media.Item
		if err = rows.Scan(&data); err != nil {
			return media.Page{}, err
		}
		if err = json.Unmarshal(data, &item); err != nil {
			return media.Page{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

func (s *Store) findTitlesByPersonOrName(ctx context.Context, scope, server, person, name string, start, size int) (media.Page, error) {
	needle, err := json.Marshal(name)
	if err != nil {
		return media.Page{}, err
	}
	rows, err := s.read.QueryContext(ctx, `WITH works AS (
 SELECT DISTINCT x.work AS rating_key
 FROM credit_people p CROSS JOIN credit_items x USING(scope,server,digest)
 WHERE p.scope=? AND p.server=? AND p.person=?
 UNION
 SELECT DISTINCT i.rating_key
 FROM lists l CROSS JOIN items i USING(scope,server,kind,key,generation)
 WHERE l.scope=? AND l.server=? AND l.kind IN ('movie','show')
 AND instr(i.data,?)>0 AND (
  EXISTS (SELECT 1 FROM json_each(i.data,'$.Role') r WHERE r.value->>'tag'=?)
  OR EXISTS (SELECT 1 FROM json_each(i.data,'$.Director') r WHERE r.value->>'tag'=?)
  OR EXISTS (SELECT 1 FROM json_each(i.data,'$.Writer') r WHERE r.value->>'tag'=?)
  OR EXISTS (SELECT 1 FROM json_each(i.data,'$.GuestStar') r WHERE r.value->>'tag'=?)
  OR EXISTS (SELECT 1 FROM json_each(i.data,'$.Producer') r WHERE r.value->>'tag'=?)
 )
)
SELECT i.data FROM works w
 CROSS JOIN items i ON i.scope=? AND i.server=? AND i.rating_key=w.rating_key
 CROSS JOIN lists l USING(scope,server,kind,key,generation)
 CROSS JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences sp USING(scope,server)
 WHERE l.kind IN ('movie','show')
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=l.section AND lib.value->>'type'=l.kind)
 AND (sp.selection IS NULL OR sp.selection='null' OR l.section IN (SELECT value FROM json_each(sp.selection)))
 GROUP BY i.rating_key ORDER BY i.data->>'year' DESC, i.rating_key LIMIT ? OFFSET ?`,
		scope, server, person, scope, server, needle, name, name, name, name, name, scope, server, size+1, start)
	if err != nil {
		return media.Page{}, err
	}
	defer rows.Close()
	page := media.Page{Start: start, Size: size, Items: []media.Item{}}
	for rows.Next() {
		if len(page.Items) == size {
			page.Next = start + size
			break
		}
		var data []byte
		var item media.Item
		if err = rows.Scan(&data); err != nil {
			return media.Page{}, err
		}
		if err = json.Unmarshal(data, &item); err != nil {
			return media.Page{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

func (s *Store) SearchTitles(ctx context.Context, scope, server, term string, start, size int) (media.Page, error) {
	if scope == "" || server == "" || term == "" || start < 0 || size < 1 || size > media.PageSize {
		return media.Page{}, ErrMissing
	}
	return s.findTitles(ctx, `(instr(lower(i.data->>'title'),lower(?))>0 OR instr(lower(i.data->>'originalTitle'),lower(?))>0)`, []any{scope, server, term, term}, start, size)
}

func (s *Store) findTitles(ctx context.Context, match string, args []any, start, size int) (media.Page, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT i.data FROM lists l
 JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences p USING(scope,server)
 CROSS JOIN items i USING(scope,server,kind,key,generation)
 WHERE l.scope=? AND l.server=? AND l.kind IN ('movie','show')
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=l.section AND lib.value->>'type'=l.kind)
 AND (p.selection IS NULL OR p.selection='null' OR l.section IN (SELECT value FROM json_each(p.selection)))
 AND `+match+` GROUP BY i.rating_key ORDER BY i.data->>'year' DESC, i.rating_key LIMIT ? OFFSET ?`, append(args, size+1, start)...)
	if err != nil {
		return media.Page{}, err
	}
	defer rows.Close()
	page := media.Page{Start: start, Size: size, Items: []media.Item{}}
	for rows.Next() {
		if len(page.Items) == size {
			page.Next = start + size
			break
		}
		var data []byte
		var item media.Item
		if err = rows.Scan(&data); err != nil {
			return media.Page{}, err
		}
		if err = json.Unmarshal(data, &item); err != nil {
			return media.Page{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

// Related finds similar movies or TV shows inside the user's synced catalogue
// by matching director, genres, and lead cast (prioritizing the same section).
func (s *Store) Related(ctx context.Context, scope, server, ratingKey string, limit int) (media.Page, error) {
	if scope == "" || server == "" || ratingKey == "" || limit < 1 || limit > media.PageSize {
		return media.Page{}, ErrMissing
	}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return media.Page{}, err
	}
	defer tx.Rollback()
	var targetKind, targetSection string
	var targetRaw []byte
	// Seek target via items_rating(scope, server, rating_key) instead of scanning all lists.
	err = tx.QueryRowContext(ctx, `SELECT l.kind, l.key, i.data
 FROM items i
 JOIN lists l USING(scope,server,kind,key,generation)
 JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences p USING(scope,server)
 WHERE i.scope=? AND i.server=? AND i.rating_key=? AND l.kind IN ('movie','show')
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=l.section AND lib.value->>'type'=l.kind)
 AND (p.selection IS NULL OR p.selection='null' OR l.section IN (SELECT value FROM json_each(p.selection)))
 LIMIT 1`, scope, server, ratingKey).Scan(&targetKind, &targetSection, &targetRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return media.Page{}, ErrMissing
	}
	if err != nil {
		return media.Page{}, err
	}
	type relatedLight struct {
		Genre          []media.Tag    `json:"Genre"`
		Director       []media.Person `json:"Director"`
		Role           []media.Person `json:"Role"`
		Rating         float64        `json:"rating"`
		AudienceRating float64        `json:"audienceRating"`
		Year           int            `json:"year"`
	}
	var target relatedLight
	if err := json.Unmarshal(targetRaw, &target); err != nil {
		return media.Page{}, err
	}
	genres := map[string]bool{}
	for _, g := range target.Genre {
		if g.Tag != "" {
			genres[g.Tag] = true
		}
	}
	directors := map[string]bool{}
	for _, d := range target.Director {
		if d.Tag != "" {
			directors[d.Tag] = true
		}
	}
	cast := map[string]bool{}
	for i, r := range target.Role {
		if i >= 4 {
			break
		}
		if r.Tag != "" {
			cast[r.Tag] = true
		}
	}
	if len(genres) == 0 && len(directors) == 0 && len(cast) == 0 {
		return media.Page{Items: []media.Item{}, Size: limit}, nil
	}
	// Precompute JSON string needles so rows with zero director/genre/cast overlap
	// skip json.Unmarshal completely (~5-8x faster on large libraries & ARM64 TV boxes).
	needles := make([][]byte, 0, len(directors)+len(genres)+len(cast))
	addNeedle := func(tag string) {
		if b, e := json.Marshal(tag); e == nil && len(b) > 2 {
			needles = append(needles, b)
		}
	}
	for tag := range directors {
		addNeedle(tag)
	}
	for tag := range genres {
		addNeedle(tag)
	}
	for tag := range cast {
		addNeedle(tag)
	}
	matchesAny := func(raw []byte) bool {
		for _, n := range needles {
			if bytes.Contains(raw, n) {
				return true
			}
		}
		return false
	}
	type scored struct {
		raw   []byte
		year  int
		score float64
	}
	var cands []scored
	seen := map[string]bool{ratingKey: true}
	const selectedClause = `
 JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences p USING(scope,server)
 CROSS JOIN items i USING(scope,server,kind,key,generation)
 WHERE l.scope=? AND l.server=?
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=l.section AND lib.value->>'type'=l.kind)
 AND (p.selection IS NULL OR p.selection='null' OR l.section IN (SELECT value FROM json_each(p.selection)))`
	scanSection := func(sectionOnly bool) error {
		query := `SELECT l.key, i.rating_key, i.data FROM lists l` + selectedClause + ` AND l.kind=? AND i.rating_key<>?`
		args := []any{scope, server, targetKind, ratingKey}
		if sectionOnly {
			query += ` AND l.key=?`
			args = append(args, targetSection)
		} else {
			query += ` AND l.key<>?`
			args = append(args, targetSection)
		}
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var secKey, rk string
			var raw []byte
			if err := rows.Scan(&secKey, &rk, &raw); err != nil {
				return err
			}
			if seen[rk] {
				continue
			}
			seen[rk] = true
			if !matchesAny(raw) {
				continue
			}
			var it relatedLight
			if err := json.Unmarshal(raw, &it); err != nil {
				return err
			}
			pts := 0.0
			for _, d := range it.Director {
				if directors[d.Tag] {
					pts += 6.0
				}
			}
			for _, g := range it.Genre {
				if genres[g.Tag] {
					pts += 3.0
				}
			}
			for i, r := range it.Role {
				if i >= 4 {
					break
				}
				if cast[r.Tag] {
					pts += 2.0
				}
			}
			if pts < 3.0 {
				continue
			}
			if secKey == targetSection {
				pts += 1.5
			}
			rating := it.AudienceRating
			if rating <= 0 {
				rating = it.Rating
			}
			pts += rating * 0.18
			// Maintain bounded top-K candidates in place to avoid copying thousands of raw JSON blobs.
			if len(cands) < limit {
				cands = append(cands, scored{raw: append([]byte(nil), raw...), year: it.Year, score: pts})
				continue
			}
			minIdx := 0
			for ci := 1; ci < len(cands); ci++ {
				if cands[ci].score < cands[minIdx].score || (cands[ci].score == cands[minIdx].score && cands[ci].year < cands[minIdx].year) {
					minIdx = ci
				}
			}
			if pts > cands[minIdx].score || (pts == cands[minIdx].score && it.Year > cands[minIdx].year) {
				cands[minIdx] = scored{raw: append([]byte(nil), raw...), year: it.Year, score: pts}
			}
		}
		return rows.Err()
	}
	if err := scanSection(true); err != nil {
		return media.Page{}, err
	}
	if len(cands) < limit {
		if err := scanSection(false); err != nil {
			return media.Page{}, err
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].year > cands[j].year
	})
	if len(cands) > limit {
		cands = cands[:limit]
	}
	items := make([]media.Item, 0, len(cands))
	for _, c := range cands {
		var full media.Item
		if err := json.Unmarshal(c.raw, &full); err != nil {
			return media.Page{}, err
		}
		items = append(items, full)
	}
	return media.Page{Items: items, Size: limit}, nil
}
