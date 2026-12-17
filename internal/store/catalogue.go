package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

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

func buildMetaQueryParts(l List, q media.Query) (string, []any, string) {
	var fromWhere string
	var args []any
	if q.LocalGenre != "" {
		fromWhere = "FROM item_tags t JOIN item_meta m ON m.scope=t.scope AND m.server=t.server AND m.kind=t.kind AND m.key=? AND m.position=t.position AND m.rating_key=t.rating_key WHERE t.scope=? AND t.server=? AND t.kind=? AND t.section=? AND t.tag_type='genre' AND t.tag=?"
		args = []any{l.Key, l.Scope, l.Server, l.Kind, effectiveSection(l), q.LocalGenre}
	} else {
		fromWhere = "FROM item_meta m WHERE m.scope=? AND m.server=? AND m.kind=? AND m.key=?"
		args = []any{l.Scope, l.Server, l.Kind, l.Key}
	}
	if q.Search != "" {
		low := strings.ToLower(q.Search)
		fromWhere += " AND (instr(m.title_low,?)>0 OR instr(m.orig_title_low,?)>0)"
		args = append(args, low, low)
	}
	switch q.Filter {
	case "watched":
		fromWhere += " AND m.watched=1"
	case "unwatched":
		fromWhere += " AND m.watched=0"
	case "progress":
		fromWhere += " AND m.in_progress=1"
	case "uhd":
		fromWhere += " AND m.is_uhd=1"
	}
	order := map[string]string{
		"":       "m.position",
		"title":  "m.title_sort COLLATE NOCASE, m.position",
		"rating": "m.rating DESC, m.position",
		"year":   "m.year DESC, m.position",
		"recent": "m.added_at DESC, m.position",
	}[q.Sort]
	return fromWhere, args, order
}

// QueryPage keeps ordinary scrolling on the indexed position range, and serves
// movie/show filters, sorts, genres, and searches via structured item_meta /
// item_tags indexes (never scanning full JSON blobs).
func (s *Store) QueryPage(ctx context.Context, l List, q media.Query) (media.Page, error) {
	if !q.Valid() || q.Kind != l.Kind || q.Key != l.Key || q.Genre != "" {
		return media.Page{}, ErrMissing
	}
	if q.Sort == "" && q.Search == "" && q.Filter == "" && q.LocalGenre == "" {
		return s.page(ctx, l, q.Start, q.Size, q.FocusKey)
	}
	if l.Kind != "movie" && l.Kind != "show" {
		return media.Page{}, ErrMissing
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
	fromWhere, args, order := buildMetaQueryParts(l, q)
	var total int
	var maxAdded int64
	if q.Sort == "recent" {
		if err = tx.QueryRowContext(ctx, "SELECT count(*), coalesce(max(m.added_at),0) "+fromWhere, args...).Scan(&total, &maxAdded); err != nil {
			return media.Page{}, err
		}
		if total > 0 && maxAdded == 0 {
			return media.Page{}, ErrMissing
		}
	} else {
		if err = tx.QueryRowContext(ctx, "SELECT count(*) "+fromWhere, args...).Scan(&total); err != nil {
			return media.Page{}, err
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT m.position "+fromWhere+" ORDER BY "+order+" LIMIT ? OFFSET ?", append(args, q.Size, q.Start)...)
	if err != nil {
		return media.Page{}, err
	}
	var positions []int
	for rows.Next() {
		var pos int
		if err = rows.Scan(&pos); err != nil {
			rows.Close()
			return media.Page{}, err
		}
		positions = append(positions, pos)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return media.Page{}, err
	}
	rows.Close()
	items, err := loadItemsByPositionsTx(ctx, tx, l, gen, positions)
	if err != nil {
		return media.Page{}, err
	}
	page := media.Page{Start: q.Start, Size: q.Size, Total: &total, Items: items}
	if q.Start+len(page.Items) < total {
		page.Next = q.Start + len(page.Items)
	}
	return page, nil
}

// JumpIndex computes first-character offsets for fast A-Z navigation in local libraries
// directly from item_meta without decoding JSON blobs.
func (s *Store) JumpIndex(ctx context.Context, l List, q media.Query) ([]media.JumpLetter, int, error) {
	if !valid(l) || (l.Kind != "movie" && l.Kind != "show") || q.Kind != l.Kind || q.Key != l.Key || q.Genre != "" || (q.Sort != "" && q.Sort != "title") {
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
	fromWhere, args, order := buildMetaQueryParts(l, q)
	rows, err := tx.QueryContext(ctx, "SELECT m.initial "+fromWhere+" ORDER BY "+order, args...)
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

// A local genre is keyed by its exact display label. Served directly from the
// normalized item_tags covering PRIMARY KEY (< 1.5ms, zero JSON scan).
func (s *Store) Genres(ctx context.Context, l List, start, size int) (media.Page, error) {
	if !valid(l) || start < 0 || size < 1 || size > media.PageSize {
		return media.Page{}, ErrMissing
	}
	rows, e := s.read.QueryContext(ctx, `SELECT DISTINCT tag
 FROM item_tags
 WHERE scope=? AND server=? AND kind=? AND section=? AND tag_type='genre'
 ORDER BY tag COLLATE NOCASE, tag LIMIT ? OFFSET ?`, l.Scope, l.Server, l.Kind, effectiveSection(l), size+1, start)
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

// PosterPaths reads only movie and TV show covers from committed item_meta rows
// (zero JSON blob reads).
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
		rows, err := s.read.QueryContext(ctx, `SELECT thumb FROM item_meta
 WHERE scope=? AND server=? AND kind=? AND key=? AND section=? AND thumb<>'' ORDER BY position`, scope, server, lib.Type, lib.Key, lib.Key)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var path string
			if err = rows.Scan(&path); err != nil {
				rows.Close()
				return nil, err
			}
			paths = append(paths, path)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, err
		}
	}
	return paths, nil
}

// Filmography searches only published movie and series lists in selected
// libraries using indexed credit_people / item_tags / item_meta tables
// (zero full-list scans even while full credits are mid-sync).
func (s *Store) Filmography(ctx context.Context, scope, server, name, person string, start, size int) (media.Page, error) {
	if scope == "" || server == "" || name == "" || start < 0 || size < 1 || size > media.PageSize {
		return media.Page{}, ErrMissing
	}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return media.Page{}, err
	}
	defer tx.Rollback()
	sections, err := activeSectionsMultiTx(ctx, tx, scope, server, "movie", "show")
	if err != nil {
		return media.Page{}, err
	}
	if len(sections) == 0 {
		return media.Page{Start: start, Size: size, Items: []media.Item{}}, nil
	}
	secPH := strings.TrimSuffix(strings.Repeat("?,", len(sections)), ",")
	var query string
	var args []any
	if person != "" {
		query = fmt.Sprintf(`WITH works AS (
 SELECT DISTINCT x.work AS rating_key
 FROM credit_people p CROSS JOIN credit_items x USING(scope,server,digest)
 WHERE p.scope=? AND p.server=? AND p.person=?
 UNION
 SELECT DISTINCT t.rating_key
 FROM item_tags t
 WHERE t.scope=? AND t.server=? AND t.kind IN ('movie','show')
 AND t.section IN (%s)
 AND t.tag_type IN ('director','actor') AND t.tag=?
 AND NOT EXISTS (SELECT 1 FROM credit_items ci WHERE ci.scope=t.scope AND ci.server=t.server AND ci.rating_key=t.rating_key)
)
SELECT m.rating_key
FROM works w
CROSS JOIN item_meta m ON m.scope=? AND m.server=? AND m.rating_key=w.rating_key
WHERE m.section IN (%s)
GROUP BY m.rating_key
ORDER BY MAX(m.year) DESC, m.rating_key
LIMIT ? OFFSET ?`, secPH, secPH)
		args = append(args, scope, server, person, scope, server)
		for _, sec := range sections {
			args = append(args, sec)
		}
		args = append(args, name, scope, server)
		for _, sec := range sections {
			args = append(args, sec)
		}
		args = append(args, size+1, start)
	} else {
		low := strings.ToLower(name)
		var nameBranch string
		var nameArgs []any
		if utf8.RuneCountInString(low) >= 3 {
			phrase := `"` + strings.ReplaceAll(low, `"`, `""`) + `"`
			nameBranch = `SELECT DISTINCT x.work AS rating_key
 FROM credit_names_fts f
 CROSS JOIN credit_names n ON n.id_seq=f.rowid
 CROSS JOIN credit_people p ON p.scope=n.scope AND p.server=n.server AND p.person=n.person
 CROSS JOIN credit_items x ON x.scope=p.scope AND x.server=p.server AND x.digest=p.digest
 WHERE credit_names_fts MATCH ? AND n.scope=? AND n.server=? AND n.tag=?
 UNION `
			nameArgs = []any{phrase, scope, server, name}
		} else if match := shortSearchMatch(low); match != "" {
			nameBranch = `SELECT DISTINCT x.work AS rating_key
 FROM credit_names_short_fts f
 CROSS JOIN credit_names n ON n.id_seq=f.rowid
 CROSS JOIN credit_people p ON p.scope=n.scope AND p.server=n.server AND p.person=n.person
 CROSS JOIN credit_items x ON x.scope=p.scope AND x.server=p.server AND x.digest=p.digest
 WHERE credit_names_short_fts MATCH ? AND n.scope=? AND n.server=? AND n.tag=?
 UNION `
			nameArgs = []any{match, scope, server, name}
		}
		query = fmt.Sprintf(`WITH works AS (
 %sSELECT DISTINCT t.rating_key
 FROM item_tags t
 WHERE t.scope=? AND t.server=? AND t.kind IN ('movie','show')
 AND t.section IN (%s)
 AND t.tag_type IN ('director','actor') AND t.tag=?
)
SELECT m.rating_key
FROM works w
CROSS JOIN item_meta m ON m.scope=? AND m.server=? AND m.rating_key=w.rating_key
WHERE m.section IN (%s)
GROUP BY m.rating_key
ORDER BY MAX(m.year) DESC, m.rating_key
LIMIT ? OFFSET ?`, nameBranch, secPH, secPH)
		args = append(args, nameArgs...)
		args = append(args, scope, server)
		for _, sec := range sections {
			args = append(args, sec)
		}
		args = append(args, name, scope, server)
		for _, sec := range sections {
			args = append(args, sec)
		}
		args = append(args, size+1, start)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return media.Page{}, err
	}
	var keys []string
	hasMore := false
	for rows.Next() {
		var rk string
		if err = rows.Scan(&rk); err != nil {
			rows.Close()
			return media.Page{}, err
		}
		if len(keys) == size {
			hasMore = true
			break
		}
		keys = append(keys, rk)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return media.Page{}, err
	}
	rows.Close()
	items, err := loadItemsByKeysTx(ctx, tx, scope, server, "", keys)
	if err != nil {
		return media.Page{}, err
	}
	page := media.Page{Start: start, Size: size, Items: items}
	if hasMore {
		page.Next = start + size
	}
	return page, nil
}

// SearchTitles searches movie and show titles across active selected libraries
// via the compact item_meta_search covering index (zero JSON blob scanning).
func (s *Store) SearchTitles(ctx context.Context, scope, server, term string, start, size int) (media.Page, error) {
	if scope == "" || server == "" || term == "" || start < 0 || size < 1 || size > media.PageSize {
		return media.Page{}, ErrMissing
	}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return media.Page{}, err
	}
	defer tx.Rollback()
	sections, err := activeSectionsMultiTx(ctx, tx, scope, server, "movie", "show")
	if err != nil {
		return media.Page{}, err
	}
	if len(sections) == 0 {
		return media.Page{Start: start, Size: size, Items: []media.Item{}}, nil
	}
	secPH := strings.TrimSuffix(strings.Repeat("?,", len(sections)), ",")
	low := strings.ToLower(term)
	args := make([]any, 0, 6+len(sections))
	args = append(args, scope, server)
	for _, sec := range sections {
		args = append(args, sec)
	}
	args = append(args, low, low, size+1, start)
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT rating_key
 FROM item_meta INDEXED BY item_meta_search
 WHERE scope=? AND server=? AND kind IN ('movie','show') AND section IN (%s)
 AND (instr(title_low,?)>0 OR instr(orig_title_low,?)>0)
 GROUP BY rating_key
 ORDER BY MAX(year) DESC, rating_key
 LIMIT ? OFFSET ?`, secPH), args...)
	if err != nil {
		return media.Page{}, err
	}
	var keys []string
	hasMore := false
	for rows.Next() {
		var rk string
		if err = rows.Scan(&rk); err != nil {
			rows.Close()
			return media.Page{}, err
		}
		if len(keys) == size {
			hasMore = true
			break
		}
		keys = append(keys, rk)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return media.Page{}, err
	}
	rows.Close()
	items, err := loadItemsByKeysTx(ctx, tx, scope, server, "", keys)
	if err != nil {
		return media.Page{}, err
	}
	page := media.Page{Start: start, Size: size, Items: items}
	if hasMore {
		page.Next = start + size
	}
	return page, nil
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
	var targetRaw, targetCreditRaw []byte
	// Seek target via items_rating_cov(scope, server, rating_key) and join enriched credit_sets if saved.
	err = tx.QueryRowContext(ctx, `SELECT l.kind, l.section, i.data, COALESCE(cs.data, X'')
 FROM items i
 JOIN lists l USING(scope,server,kind,key,generation)
 JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences p USING(scope,server)
 LEFT JOIN credit_items ci ON ci.scope=i.scope AND ci.server=i.server AND ci.rating_key=i.rating_key
 LEFT JOIN credit_sets cs ON cs.scope=ci.scope AND cs.server=ci.server AND cs.digest=ci.digest
 WHERE i.scope=? AND i.server=? AND i.rating_key=? AND l.kind IN ('movie','show')
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=l.section AND lib.value->>'type'=l.kind)
 AND (p.selection IS NULL OR p.selection='null' OR l.section IN (SELECT value FROM json_each(p.selection)))
 LIMIT 1`, scope, server, ratingKey).Scan(&targetKind, &targetSection, &targetRaw, &targetCreditRaw)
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
	if len(targetCreditRaw) > 0 {
		var cs creditSet
		if err := json.Unmarshal(targetCreditRaw, &cs); err == nil {
			if len(cs.Director) > 0 {
				target.Director = cs.Director
			}
			if len(cs.Role) > 0 {
				target.Role = cs.Role
			}
		}
	}
	// Deduplicate target's directors, genres, and top-4 actors.
	dedup := func(in []string) []string {
		seen := make(map[string]bool, len(in))
		out := make([]string, 0, len(in))
		for _, v := range in {
			if v != "" && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
		return out
	}
	var dirTags, genTags, actTags []string
	for _, d := range target.Director {
		dirTags = append(dirTags, d.Tag)
	}
	for _, g := range target.Genre {
		genTags = append(genTags, g.Tag)
	}
	for i, r := range target.Role {
		if i >= 4 {
			break
		}
		actTags = append(actTags, r.Tag)
	}
	dirTags = dedup(dirTags)
	genTags = dedup(genTags)
	actTags = dedup(actTags)
	if len(dirTags) == 0 && len(genTags) == 0 && len(actTags) == 0 {
		return media.Page{Items: []media.Item{}, Size: limit}, nil
	}
	sections, err := activeSectionsMultiTx(ctx, tx, scope, server, targetKind)
	if err != nil {
		return media.Page{}, err
	}
	if len(sections) == 0 {
		return media.Page{Items: []media.Item{}, Size: limit}, nil
	}
	secPH := strings.TrimSuffix(strings.Repeat("?,", len(sections)), ",")
	var branches []string
	var args []any
	addBranch := func(tagType string, weight float64, tags []string) {
		if len(tags) == 0 {
			return
		}
		tagPH := strings.TrimSuffix(strings.Repeat("?,", len(tags)), ",")
		branches = append(branches, fmt.Sprintf(
			`SELECT rating_key, %g AS pts, MAX(CASE WHEN section=? THEN 1 ELSE 0 END) AS same_sec, MAX(rating) AS rating, MAX(year) AS year
 FROM item_tags
 WHERE scope=? AND server=? AND kind=? AND tag_type=? AND tag IN (%s)
 AND section IN (%s) AND rating_key<>?
 GROUP BY rating_key, tag`,
			weight, tagPH, secPH,
		))
		args = append(args, targetSection, scope, server, targetKind, tagType)
		for _, t := range tags {
			args = append(args, t)
		}
		for _, sec := range sections {
			args = append(args, sec)
		}
		args = append(args, ratingKey)
	}
	addBranch("director", 6.0, dirTags)
	addBranch("genre", 3.0, genTags)
	addBranch("actor", 2.0, actTags)

	query := fmt.Sprintf(`SELECT rating_key
 FROM (%s)
 GROUP BY rating_key
 HAVING SUM(pts) >= 3.0
 ORDER BY (SUM(pts) + MAX(same_sec) * 1.5 + MAX(rating) * 0.18) DESC, MAX(year) DESC
 LIMIT ?`, strings.Join(branches, "\n UNION ALL\n"))
	args = append(args, limit)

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

	items, err := loadItemsByKeysTx(ctx, tx, scope, server, targetKind, keys)
	if err != nil {
		return media.Page{}, err
	}
	return media.Page{Items: items, Size: limit}, nil
}
