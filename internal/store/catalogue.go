package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/neverafraid1/plexbridge-kodi/internal/plex"
)

// Only display metadata is persisted here. Server credentials never enter SQLite.
func (s *Store) SaveLibraries(ctx context.Context, scope, server, name string, sections []plex.Section) error {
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
func (s *Store) Libraries(ctx context.Context, scope, server string) (string, []plex.Section, error) {
	var raw []byte
	var name string
	err := s.read.QueryRowContext(ctx, "SELECT name,sections FROM catalogue WHERE scope=? AND server=?", scope, server).Scan(&name, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrMissing
	}
	if err != nil {
		return "", nil, err
	}
	var sections []plex.Section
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

func (s *Store) Item(ctx context.Context, scope, server, key string) (plex.Item, error) {
	var data []byte
	var section, kind string
	err := s.read.QueryRowContext(ctx, `SELECT i.data,l.section,l.kind FROM items i JOIN lists l USING(scope,server,kind,key,generation)
 WHERE i.scope=? AND i.server=? AND i.rating_key=? LIMIT 1`, scope, server, key).Scan(&data, &section, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return plex.Item{}, ErrMissing
	}
	if err != nil {
		return plex.Item{}, err
	}
	if err = s.CheckLocal(ctx, scope, server, section, kind); err != nil {
		return plex.Item{}, err
	}
	items := make([]plex.Item, 1)
	if err = json.Unmarshal(data, &items[0]); err == nil {
		err = s.AttachCredits(ctx, scope, server, items)
	}
	return items[0], err
}

// QueryPage keeps ordinary scrolling on the indexed position range. Only
// explicit searches/sorts scan the movie or show list (never all episodes).
func (s *Store) QueryPage(ctx context.Context, l List, q plex.Query) (plex.Page, error) {
	if !q.Valid() || q.Kind != l.Kind || q.Key != l.Key || q.Genre != "" {
		return plex.Page{}, ErrMissing
	}
	if q.Sort == "" && q.Search == "" && q.Filter == "" && q.LocalGenre == "" {
		return s.page(ctx, l, q.Start, q.Size, q.FocusKey)
	}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return plex.Page{}, err
	}
	defer tx.Rollback()
	var gen string
	if err = tx.QueryRowContext(ctx, "SELECT generation FROM lists WHERE scope=? AND server=? AND kind=? AND key=?", l.Scope, l.Server, l.Kind, l.Key).Scan(&gen); err != nil {
		return plex.Page{}, err
	}
	args := []any{l.Scope, l.Server, l.Kind, l.Key, gen}
	where := "scope=? AND server=? AND kind=? AND key=? AND generation=?"
	if q.LocalGenre != "" {
		where += " AND EXISTS(SELECT 1 FROM json_each(items.data,'$.Genre') g WHERE json_extract(g.value,'$.tag')=?)"
		args = append(args, q.LocalGenre)
	}
	if q.Search != "" {
		where += " AND instr(lower(json_extract(data,'$.title')),lower(?))>0"
		args = append(args, q.Search)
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
	}
	order := map[string]string{"": "position", "title": "coalesce(json_extract(data,'$.titleSort'),json_extract(data,'$.title')) COLLATE NOCASE", "rating": "json_extract(data,'$.rating') DESC", "year": "json_extract(data,'$.year') DESC", "recent": "json_extract(data,'$.addedAt') DESC"}[q.Sort]
	if q.Sort == "recent" {
		var added int64
		if err = tx.QueryRowContext(ctx, "SELECT coalesce(json_extract(data,'$.addedAt'),0) FROM items WHERE "+where+" LIMIT 1", args...).Scan(&added); err != nil || added == 0 {
			return plex.Page{}, ErrMissing
		}
	}
	var total int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM items WHERE "+where, args...).Scan(&total); err != nil {
		return plex.Page{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT data FROM items WHERE "+where+" ORDER BY "+order+",position LIMIT ? OFFSET ?", append(args, q.Size, q.Start)...)
	if err != nil {
		return plex.Page{}, err
	}
	defer rows.Close()
	page := plex.Page{Start: q.Start, Size: q.Size, Total: &total, Items: []plex.Item{}}
	for rows.Next() {
		var b []byte
		var item plex.Item
		if err = rows.Scan(&b); err != nil {
			return plex.Page{}, err
		}
		if err = json.Unmarshal(b, &item); err != nil {
			return plex.Page{}, err
		}
		page.Items = append(page.Items, item)
	}
	if q.Start+len(page.Items) < total {
		page.Next = q.Start + len(page.Items)
	}
	return page, rows.Err()
}

// A local genre is keyed by its exact display label. Plex section lists
// do not include the numeric IDs used by the online filter API.
func (s *Store) Genres(ctx context.Context, l List, start, size int) (plex.Page, error) {
	if !valid(l) || start < 0 || size < 1 || size > plex.PageSize {
		return plex.Page{}, ErrMissing
	}
	rows, e := s.read.QueryContext(ctx, `SELECT DISTINCT json_extract(g.value,'$.tag') AS tag
 FROM lists l JOIN items i USING(scope,server,kind,key,generation),json_each(i.data,'$.Genre') g
 WHERE l.scope=? AND l.server=? AND l.kind=? AND l.key=? AND tag IS NOT NULL AND tag<>''
 ORDER BY tag COLLATE NOCASE,tag LIMIT ? OFFSET ?`, l.Scope, l.Server, l.Kind, l.Key, size+1, start)
	if e != nil {
		return plex.Page{}, e
	}
	defer rows.Close()
	page := plex.Page{Start: start, Size: size, Items: []plex.Item{}}
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return plex.Page{}, err
		}
		if len(page.Items) == size {
			page.Next = start + size
			break
		}
		page.Items = append(page.Items, plex.Item{RatingKey: "local:" + tag, Type: "genre", Title: tag})
	}
	if err := rows.Err(); err != nil {
		return plex.Page{}, err
	}
	if start == 0 && len(page.Items) == 0 {
		return plex.Page{}, ErrMissing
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
func (s *Store) Filmography(ctx context.Context, scope, server, name, person string, start, size int) (plex.Page, error) {
	if scope == "" || server == "" || name == "" || start < 0 || size < 1 || size > plex.PageSize {
		return plex.Page{}, ErrMissing
	}
	// Skip parsing JSON for titles that cannot match. Items are encoded by
	// json.Marshal in AppendBatch. Check the exact Role tag even on a text hit.
	needle, err := json.Marshal(name)
	if err != nil {
		return plex.Page{}, err
	}
	match := "instr(i.data,?)>0 AND EXISTS (SELECT 1 FROM json_each(i.data,'$.Role') r WHERE r.value->>'tag'=?)"
	args := []any{scope, server, needle, name}
	if person != "" {
		match = `i.rating_key IN (SELECT x.work FROM credit_people p JOIN credit_items x USING(scope,server,digest)
           WHERE p.scope=? AND p.server=? AND p.person=?)`
		args = []any{scope, server, scope, server, person}
	}
	return s.findTitles(ctx, match, args, start, size)
}

func (s *Store) SearchTitles(ctx context.Context, scope, server, term string, start, size int) (plex.Page, error) {
	if scope == "" || server == "" || term == "" || start < 0 || size < 1 || size > plex.PageSize {
		return plex.Page{}, ErrMissing
	}
	return s.findTitles(ctx, `(instr(lower(i.data->>'title'),lower(?))>0 OR instr(lower(i.data->>'originalTitle'),lower(?))>0)`, []any{scope, server, term, term}, start, size)
}

func (s *Store) findTitles(ctx context.Context, match string, args []any, start, size int) (plex.Page, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT i.data FROM lists l
 JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences p USING(scope,server)
 CROSS JOIN items i USING(scope,server,kind,key,generation)
 WHERE l.scope=? AND l.server=? AND l.kind IN ('movie','show')
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=l.section AND lib.value->>'type'=l.kind)
 AND (p.selection IS NULL OR p.selection='null' OR l.section IN (SELECT value FROM json_each(p.selection)))
 AND `+match+` GROUP BY i.rating_key ORDER BY i.data->>'year' DESC, i.rating_key LIMIT ? OFFSET ?`, append(args, size+1, start)...)
	if err != nil {
		return plex.Page{}, err
	}
	defer rows.Close()
	page := plex.Page{Start: start, Size: size, Items: []plex.Item{}}
	for rows.Next() {
		if len(page.Items) == size {
			page.Next = start + size
			break
		}
		var data []byte
		var item plex.Item
		if err = rows.Scan(&data); err != nil {
			return plex.Page{}, err
		}
		if err = json.Unmarshal(data, &item); err != nil {
			return plex.Page{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}
