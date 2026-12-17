package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

type mediaDimLight struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

type indexItemLight struct {
	Title           string          `json:"title"`
	TitleSort       string          `json:"titleSort"`
	OriginalTitle   string          `json:"originalTitle"`
	Thumb           string          `json:"thumb"`
	ClearLogo       string          `json:"clearLogo"`
	Year            int             `json:"year"`
	AddedAt         int64           `json:"addedAt"`
	Rating          float64         `json:"rating"`
	AudienceRating  float64         `json:"audienceRating"`
	ViewCount       int             `json:"viewCount"`
	ViewOffset      int64           `json:"viewOffset"`
	LeafCount       *media.FlexInt  `json:"leafCount"`
	ViewedLeafCount *media.FlexInt  `json:"viewedLeafCount"`
	Media           []mediaDimLight `json:"Media"`
	Genre           []media.Tag     `json:"Genre"`
	Collection      []media.Tag     `json:"Collection"`
	Director        []media.Person  `json:"Director"`
	Role            []media.Person  `json:"Role"`
}

// stagedItem holds pre-extracted scalar and tag fields captured during
// AppendBatch so FinishBatch never reads back or re-unmarshals JSON blobs.
type stagedItem struct {
	pos          int
	ratingKey    string
	titleSort    string
	titleLow     string
	origTitleLow string
	initial      string
	thumb        string
	clearLogo    string
	year         int
	rating       float64
	addedAt      int64
	watched      int
	inProgress   int
	isUHD        int
	collections  []string
	genres       []string
	directors    []string
	actors       []string
}

func effectiveSection(l List) string {
	if l.Section != "" {
		return l.Section
	}
	return l.Key
}

func watchFlags(kind string, viewCount int, viewOffset int64, leafCount, viewedLeafCount *media.FlexInt) (watched, inProgress int) {
	if kind == "show" {
		leaf := 0
		if leafCount != nil {
			leaf = int(*leafCount)
		}
		viewed := 0
		if viewedLeafCount != nil {
			viewed = int(*viewedLeafCount)
		}
		if leaf > 0 && viewed >= leaf {
			return 1, 0
		}
		if viewed > 0 {
			return 0, 1
		}
		return 0, 0
	}
	if viewCount > 0 {
		watched = 1
	}
	if viewOffset > 0 {
		inProgress = 1
	}
	return watched, inProgress
}

func sortInitial(sortTitle string) string {
	if len(sortTitle) == 0 {
		return ""
	}
	c := sortTitle[0]
	if c >= 'a' && c <= 'z' {
		return string(c - 'a' + 'A')
	}
	if c >= 'A' && c <= 'Z' {
		return string(c)
	}
	return ""
}

func bestScalarRating(audience, critic float64) float64 {
	best := audience
	if critic > best {
		best = critic
	}
	if best < 0 {
		return 0
	}
	return best
}

func stageFromMediaItem(kind string, pos int, it *media.Item) stagedItem {
	sortTitle := it.TitleSort
	if sortTitle == "" {
		sortTitle = it.Title
	}
	watched, inProgress := watchFlags(kind, it.ViewCount, it.ViewOffset, it.LeafCount, it.ViewedLeafCount)
	isUHD := 0
	for _, m := range it.Media {
		if m.Height >= 2160 || m.Width >= 3800 {
			isUHD = 1
			break
		}
	}
	st := stagedItem{
		pos:          pos,
		ratingKey:    it.RatingKey,
		titleSort:    sortTitle,
		titleLow:     strings.ToLower(it.Title),
		origTitleLow: strings.ToLower(it.OriginalTitle),
		initial:      sortInitial(sortTitle),
		thumb:        it.Thumb,
		clearLogo:    it.ClearLogo,
		year:         it.Year,
		rating:       bestScalarRating(it.AudienceRating, it.Rating),
		addedAt:      it.AddedAt,
		watched:      watched,
		inProgress:   inProgress,
		isUHD:        isUHD,
	}
	for _, c := range it.Collection {
		if c.Tag != "" {
			st.collections = append(st.collections, c.Tag)
		}
	}
	for _, g := range it.Genre {
		if g.Tag != "" {
			st.genres = append(st.genres, g.Tag)
		}
	}
	for _, d := range it.Director {
		if d.Tag != "" {
			st.directors = append(st.directors, d.Tag)
		}
	}
	for i, a := range it.Role {
		if i >= 4 {
			break
		}
		if a.Tag != "" {
			st.actors = append(st.actors, a.Tag)
		}
	}
	return st
}

func stageFromLight(kind string, pos int, rk string, it *indexItemLight) stagedItem {
	sortTitle := it.TitleSort
	if sortTitle == "" {
		sortTitle = it.Title
	}
	watched, inProgress := watchFlags(kind, it.ViewCount, it.ViewOffset, it.LeafCount, it.ViewedLeafCount)
	isUHD := 0
	for _, m := range it.Media {
		if m.Height >= 2160 || m.Width >= 3800 {
			isUHD = 1
			break
		}
	}
	st := stagedItem{
		pos:          pos,
		ratingKey:    rk,
		titleSort:    sortTitle,
		titleLow:     strings.ToLower(it.Title),
		origTitleLow: strings.ToLower(it.OriginalTitle),
		initial:      sortInitial(sortTitle),
		thumb:        it.Thumb,
		clearLogo:    it.ClearLogo,
		year:         it.Year,
		rating:       bestScalarRating(it.AudienceRating, it.Rating),
		addedAt:      it.AddedAt,
		watched:      watched,
		inProgress:   inProgress,
		isUHD:        isUHD,
	}
	for _, c := range it.Collection {
		if c.Tag != "" {
			st.collections = append(st.collections, c.Tag)
		}
	}
	for _, g := range it.Genre {
		if g.Tag != "" {
			st.genres = append(st.genres, g.Tag)
		}
	}
	for _, d := range it.Director {
		if d.Tag != "" {
			st.directors = append(st.directors, d.Tag)
		}
	}
	for i, a := range it.Role {
		if i >= 4 {
			break
		}
		if a.Tag != "" {
			st.actors = append(st.actors, a.Tag)
		}
	}
	return st
}

// shortSearchGrams emits space-separated tokens for contentless FTS5 unicode61:
// full alphanumeric words plus every non-ASCII unigram and adjacent non-ASCII
// bigram so 1–2 char CJK/Unicode searches ("诺兰", "朝伟", "周") run in < 0.5ms.
func shortSearchGrams(tagLow string) string {
	var b strings.Builder
	seen := make(map[string]struct{}, 16)
	emit := func(tok string) {
		if tok == "" {
			return
		}
		if _, ok := seen[tok]; ok {
			return
		}
		seen[tok] = struct{}{}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(tok)
	}
	var run []rune
	flush := func() {
		if len(run) == 0 {
			return
		}
		emit(string(run))
		var nonASCII []rune
		for _, r := range run {
			if r >= 0x80 {
				nonASCII = append(nonASCII, r)
				emit(string(r))
			} else {
				nonASCII = nonASCII[:0]
			}
			if n := len(nonASCII); n >= 2 {
				emit(string(nonASCII[n-2 : n]))
			}
		}
		run = run[:0]
	}
	for _, r := range tagLow {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			run = append(run, r)
		} else {
			flush()
		}
	}
	flush()
	return b.String()
}

// shortSearchMatch builds an FTS5 MATCH expression for 1–2 rune queries against
// credit_names_short_fts (exact token match for non-ASCII CJK, prefix match for
// 1–2 char ASCII words). Returns "" if term contains no searchable runes.
func shortSearchMatch(low string) string {
	var exprs []string
	var run []rune
	flush := func() {
		if len(run) == 0 {
			return
		}
		tok := strings.ReplaceAll(string(run), `"`, `""`)
		hasNonASCII := false
		for _, r := range run {
			if r >= 0x80 {
				hasNonASCII = true
				break
			}
		}
		if hasNonASCII {
			exprs = append(exprs, `"`+tok+`"`)
		} else {
			exprs = append(exprs, `"`+tok+`"*`)
		}
		run = run[:0]
	}
	for _, r := range low {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			run = append(run, r)
		} else {
			flush()
		}
	}
	flush()
	return strings.Join(exprs, " AND ")
}

// indexListTx rebuilds item_meta and item_tags for a committed movie or show
// list, merging any enriched credits/media already stored in credit_items.
func indexListTx(ctx context.Context, tx *sql.Tx, l List, generation string, staged []stagedItem) error {
	if l.Kind != "movie" && l.Kind != "show" {
		return nil
	}
	sec := effectiveSection(l)
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM item_meta WHERE scope=? AND server=? AND kind=? AND key=?`,
		l.Scope, l.Server, l.Kind, l.Key,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM item_tags WHERE scope=? AND server=? AND kind=? AND section=?`,
		l.Scope, l.Server, l.Kind, sec,
	); err != nil {
		return err
	}
	batch := staged
	if batch == nil {
		rows, err := tx.QueryContext(ctx,
			`SELECT rating_key, position, data FROM items WHERE scope=? AND server=? AND kind=? AND key=? AND generation=?`,
			l.Scope, l.Server, l.Kind, l.Key, generation,
		)
		if err != nil {
			return err
		}
		type rawRow struct {
			rk   string
			pos  int
			data []byte
		}
		var raws []rawRow
		for rows.Next() {
			var r rawRow
			if err = rows.Scan(&r.rk, &r.pos, &r.data); err != nil {
				rows.Close()
				return err
			}
			r.data = append([]byte(nil), r.data...)
			raws = append(raws, r)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		batch = make([]stagedItem, 0, len(raws))
		for _, r := range raws {
			var it indexItemLight
			if err = json.Unmarshal(r.data, &it); err != nil {
				return err
			}
			batch = append(batch, stageFromLight(l.Kind, r.pos, r.rk, &it))
		}
	}
	if len(batch) == 0 {
		return nil
	}

	// Overlay any enriched credits/media/clearLogo from credit_items + credit_sets
	// so full/delta re-indexing never drops cast, directors, or 4K flags saved earlier.
	byKey := make(map[string]int, len(batch))
	keys := make([]string, len(batch))
	for i := range batch {
		byKey[batch[i].ratingKey] = i
		keys[i] = batch[i].ratingKey
	}
	decodedSets := make(map[string]creditSet)
	const chunk = 400
	for start := 0; start < len(keys); start += chunk {
		part := keys[start:min(start+chunk, len(keys))]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := make([]any, 0, 2+len(part))
		args = append(args, l.Scope, l.Server)
		for _, k := range part {
			args = append(args, k)
		}
		crows, err := tx.QueryContext(ctx, fmt.Sprintf(
			`SELECT rating_key, digest, data, details FROM credit_items JOIN credit_sets USING(scope,server,digest) WHERE scope=? AND server=? AND rating_key IN (%s)`, ph,
		), args...)
		if err != nil {
			return err
		}
		for crows.Next() {
			var rk string
			var digest, csRaw, detRaw []byte
			if err = crows.Scan(&rk, &digest, &csRaw, &detRaw); err != nil {
				crows.Close()
				return err
			}
			idx, ok := byKey[rk]
			if !ok {
				continue
			}
			st := &batch[idx]
			cs, ok := decodedSets[string(digest)]
			if !ok {
				if err = json.Unmarshal(csRaw, &cs); err != nil {
					crows.Close()
					return err
				}
				decodedSets[string(digest)] = cs
			}
			if len(cs.Director) > 0 {
				st.directors = st.directors[:0]
				for _, d := range cs.Director {
					if d.Tag != "" {
						st.directors = append(st.directors, d.Tag)
					}
				}
			}
			if len(cs.Role) > 0 {
				st.actors = st.actors[:0]
				for i, a := range cs.Role {
					if i >= 4 {
						break
					}
					if a.Tag != "" {
						st.actors = append(st.actors, a.Tag)
					}
				}
			}
			var det details
			if err = json.Unmarshal(detRaw, &det); err == nil {
				if st.clearLogo == "" && det.ClearLogo != "" {
					st.clearLogo = det.ClearLogo
				}
				if st.isUHD == 0 {
					for _, m := range det.Media {
						if m.Height >= 2160 || m.Width >= 3800 {
							st.isUHD = 1
							break
						}
					}
				}
			}
		}
		if err = crows.Err(); err != nil {
			crows.Close()
			return err
		}
		crows.Close()
	}

	insMeta, err := tx.PrepareContext(ctx,
		`INSERT OR REPLACE INTO item_meta(scope,server,kind,key,section,position,rating_key,title_sort,title_low,orig_title_low,initial,thumb,clear_logo,year,rating,added_at,watched,in_progress,is_uhd) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
	)
	if err != nil {
		return err
	}
	defer insMeta.Close()

	insTag, err := tx.PrepareContext(ctx,
		`INSERT OR IGNORE INTO item_tags(scope,server,kind,section,tag_type,tag,rating_key,year,rating,position) VALUES(?,?,?,?,?,?,?,?,?,?)`,
	)
	if err != nil {
		return err
	}
	defer insTag.Close()

	for i := range batch {
		st := &batch[i]
		if _, err = insMeta.ExecContext(ctx,
			l.Scope, l.Server, l.Kind, l.Key, sec, st.pos, st.ratingKey,
			st.titleSort, st.titleLow, st.origTitleLow, st.initial, st.thumb, st.clearLogo,
			st.year, st.rating, st.addedAt, st.watched, st.inProgress, st.isUHD,
		); err != nil {
			return err
		}
		emit := func(tagType string, tags []string) error {
			for _, tag := range tags {
				if tag == "" {
					continue
				}
				if _, e := insTag.ExecContext(ctx, l.Scope, l.Server, l.Kind, sec, tagType, tag, st.ratingKey, st.year, st.rating, st.pos); e != nil {
					return e
				}
			}
			return nil
		}
		if err = emit("collection", st.collections); err != nil {
			return err
		}
		if err = emit("genre", st.genres); err != nil {
			return err
		}
		if err = emit("director", st.directors); err != nil {
			return err
		}
		if err = emit("actor", st.actors); err != nil {
			return err
		}
	}
	return nil
}

// backfillItemIndexes populates item_meta and item_tags for any non-empty
// movie/show list not yet present in item_meta (safe for 0-tag libraries too).
func backfillItemIndexes(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT l.scope, l.server, l.kind, l.key, l.section, l.generation
 FROM lists l
 WHERE l.kind IN ('movie','show') AND l.count > 0
 AND NOT EXISTS (
  SELECT 1 FROM item_meta m
  WHERE m.scope=l.scope AND m.server=l.server AND m.kind=l.kind AND m.key=l.key
 )`)
	if err != nil {
		return err
	}
	type listGen struct {
		list List
		gen  string
	}
	var todo []listGen
	for rows.Next() {
		var lg listGen
		if err = rows.Scan(&lg.list.Scope, &lg.list.Server, &lg.list.Kind, &lg.list.Key, &lg.list.Section, &lg.gen); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, lg)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(todo) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, lg := range todo {
		sec := effectiveSection(lg.list)
		if lg.list.Section == "" {
			if _, err = tx.ExecContext(ctx, `UPDATE lists SET section=? WHERE scope=? AND server=? AND kind=? AND key=?`,
				sec, lg.list.Scope, lg.list.Server, lg.list.Kind, lg.list.Key); err != nil {
				return err
			}
			lg.list.Section = sec
		}
		if err = indexListTx(ctx, tx, lg.list, lg.gen, nil); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// backfillCreditNames populates credit_names (+ credit_names_fts via triggers)
// and credit_names_short_fts once for existing databases.
func backfillCreditNames(ctx context.Context, db *sql.DB) error {
	var hasNames, hasSets int
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credit_names LIMIT 1), EXISTS(SELECT 1 FROM credit_sets LIMIT 1)`).Scan(&hasNames, &hasSets); err != nil {
		return err
	}
	if hasSets == 0 {
		return nil
	}
	if hasNames != 0 {
		// If credit_names already exists (e.g. upgrading local preview DB), ensure credit_names_short_fts is populated.
		var hasShort int
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credit_names_short_fts LIMIT 1)`).Scan(&hasShort); err != nil {
			return err
		}
		if hasShort != 0 {
			return nil
		}
		rows, err := db.QueryContext(ctx, `SELECT id_seq, tag_low FROM credit_names`)
		if err != nil {
			return err
		}
		type pair struct {
			id  int64
			low string
		}
		var all []pair
		for rows.Next() {
			var p pair
			if err = rows.Scan(&p.id, &p.low); err != nil {
				rows.Close()
				return err
			}
			all = append(all, p)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		ins, err := tx.PrepareContext(ctx, `INSERT INTO credit_names_short_fts(rowid, grams) VALUES(?, ?)`)
		if err != nil {
			return err
		}
		defer ins.Close()
		for _, p := range all {
			if grams := shortSearchGrams(p.low); grams != "" {
				if _, err = ins.ExecContext(ctx, p.id, grams); err != nil {
					return err
				}
			}
		}
		return tx.Commit()
	}

	rows, err := db.QueryContext(ctx, `SELECT scope, server, data FROM credit_sets`)
	if err != nil {
		return err
	}
	type personKey struct{ scope, server, id string }
	type personVal struct {
		tag, tagLow, tagKey, thumb string
		pid                        int64
	}
	people := make(map[personKey]personVal, 16384)
	for rows.Next() {
		var scope, server string
		var raw []byte
		if err = rows.Scan(&scope, &server, &raw); err != nil {
			rows.Close()
			return err
		}
		var cs creditSet
		if err = json.Unmarshal(raw, &cs); err != nil {
			rows.Close()
			return err
		}
		for _, grp := range [][]media.Person{cs.Role, cs.Director, cs.Writer, cs.GuestStar, cs.Producer} {
			for _, p := range grp {
				if p.Tag == "" {
					continue
				}
				k := personKey{scope: scope, server: server, id: p.Identity()}
				if cur, ok := people[k]; ok {
					if cur.thumb == "" && p.Thumb != "" {
						cur.thumb = p.Thumb
						people[k] = cur
					}
					continue
				}
				people[k] = personVal{
					tag:    p.Tag,
					tagLow: strings.ToLower(p.Tag),
					pid:    int64(p.ID),
					tagKey: p.TagKey,
					thumb:  p.Thumb,
				}
			}
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(people) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO credit_names(scope,server,person,tag,tag_low,pid,tag_key,thumb) VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	insShort, err := tx.PrepareContext(ctx, `INSERT INTO credit_names_short_fts(rowid, grams) VALUES(?, ?)`)
	if err != nil {
		return err
	}
	defer insShort.Close()
	for k, v := range people {
		res, err := stmt.ExecContext(ctx, k.scope, k.server, k.id, v.tag, v.tagLow, v.pid, v.tagKey, v.thumb)
		if err != nil {
			return err
		}
		if idSeq, err := res.LastInsertId(); err == nil && idSeq > 0 {
			if grams := shortSearchGrams(v.tagLow); grams != "" {
				if _, err = insShort.ExecContext(ctx, idSeq, grams); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit()
}

func activeSectionsMultiTx(ctx context.Context, tx *sql.Tx, scope, server string, kinds ...string) ([]string, error) {
	if len(kinds) == 0 {
		return nil, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")
	args := make([]any, 0, 2+len(kinds))
	args = append(args, scope, server)
	for _, k := range kinds {
		args = append(args, k)
	}
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT DISTINCT l.section
 FROM lists l
 JOIN catalogue c USING(scope,server)
 LEFT JOIN sync_preferences p USING(scope,server)
 WHERE l.scope=? AND l.server=? AND l.kind IN (%s)
 AND EXISTS (SELECT 1 FROM json_each(c.sections) lib WHERE lib.value->>'key'=l.section AND lib.value->>'type'=l.kind)
 AND (p.selection IS NULL OR p.selection='null' OR l.section IN (SELECT value FROM json_each(p.selection)))`, ph), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sec string
		if err = rows.Scan(&sec); err != nil {
			return nil, err
		}
		out = append(out, sec)
	}
	return out, rows.Err()
}

// loadItemsByKeysTx fetches active list items for an ordered slice of ratingKeys
// via the items_rating_cov covering index in one round-trip.
func loadItemsByKeysTx(ctx context.Context, tx *sql.Tx, scope, server, kind string, keys []string) ([]media.Item, error) {
	if len(keys) == 0 {
		return []media.Item{}, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",")
	var query string
	args := make([]any, 0, 3+len(keys))
	args = append(args, scope, server)
	if kind != "" {
		query = fmt.Sprintf(`SELECT i.rating_key, i.data
 FROM items i
 JOIN lists l USING(scope,server,kind,key,generation)
 WHERE i.scope=? AND i.server=? AND i.kind=? AND i.rating_key IN (%s)`, placeholders)
		args = append(args, kind)
	} else {
		query = fmt.Sprintf(`SELECT i.rating_key, i.data
 FROM items i
 JOIN lists l USING(scope,server,kind,key,generation)
 WHERE i.scope=? AND i.server=? AND i.kind IN ('movie','show') AND i.rating_key IN (%s)`, placeholders)
	}
	for _, k := range keys {
		args = append(args, k)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byKey := make(map[string]media.Item, len(keys))
	for rows.Next() {
		var rk string
		var raw []byte
		if err = rows.Scan(&rk, &raw); err != nil {
			return nil, err
		}
		if _, exists := byKey[rk]; exists {
			continue
		}
		var item media.Item
		if err = json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		byKey[rk] = item
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	out := make([]media.Item, 0, len(byKey))
	for _, k := range keys {
		if it, ok := byKey[k]; ok {
			out = append(out, it)
		}
	}
	return out, nil
}

// loadItemsByPositionsTx loads full media.Item JSON blobs ONLY for the winning
// page positions via items' exact PRIMARY KEY (scope,server,kind,key,generation,position).
func loadItemsByPositionsTx(ctx context.Context, tx *sql.Tx, l List, gen string, positions []int) ([]media.Item, error) {
	if len(positions) == 0 {
		return []media.Item{}, nil
	}
	byPos := make(map[int]media.Item, len(positions))
	const chunk = 500
	for start := 0; start < len(positions); start += chunk {
		part := positions[start:min(start+chunk, len(positions))]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := make([]any, 0, 5+len(part))
		args = append(args, l.Scope, l.Server, l.Kind, l.Key, gen)
		for _, pos := range part {
			args = append(args, pos)
		}
		rows, err := tx.QueryContext(ctx, fmt.Sprintf(
			`SELECT position, data FROM items WHERE scope=? AND server=? AND kind=? AND key=? AND generation=? AND position IN (%s)`, ph,
		), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var pos int
			var raw []byte
			if err = rows.Scan(&pos, &raw); err != nil {
				rows.Close()
				return nil, err
			}
			var it media.Item
			if err = json.Unmarshal(raw, &it); err != nil {
				rows.Close()
				return nil, err
			}
			byPos[pos] = it
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	out := make([]media.Item, 0, len(byPos))
	for _, pos := range positions {
		if it, ok := byPos[pos]; ok {
			out = append(out, it)
		}
	}
	return out, nil
}
