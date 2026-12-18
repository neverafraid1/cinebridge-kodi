package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/pinyin"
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
	Art             string          `json:"art"`
	ClearLogo       string          `json:"clearLogo"`
	Year            int             `json:"year"`
	AddedAt         int64           `json:"addedAt"`
	Duration        int64           `json:"duration"`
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
	title        string
	titleSort    string
	titleLow     string
	origTitleLow string
	pinyinLow    string
	initial      string
	thumb        string
	art          string
	clearLogo    string
	year         int
	rating       float64
	addedAt      int64
	watched      int
	inProgress   int
	progress     int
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

func watchProgressPct(kind string, viewCount int, viewOffset, duration int64, leafCount, viewedLeafCount *media.FlexInt) int {
	if kind == "show" {
		if leafCount != nil && viewedLeafCount != nil {
			leaf, viewed := int(*leafCount), int(*viewedLeafCount)
			if leaf > 0 && viewed > 0 && viewed < leaf {
				return max(2, min(98, int(100*viewed/leaf)))
			}
		}
		return 0
	}
	if viewOffset > 0 && duration > 0 {
		return max(1, min(99, int(100*viewOffset/duration)))
	}
	return 0
}

func metaCardItem(kind, rk, title, thumb, art, clearLogo string, year int, rating float64, watched, prog int) media.Item {
	it := media.Item{
		RatingKey: rk,
		Type:      kind,
		Title:     title,
		Year:      year,
		Thumb:     thumb,
		Art:       art,
		ClearLogo: clearLogo,
		Rating:    rating,
		Progress:  prog,
	}
	if watched > 0 {
		it.ViewCount = 1
	}
	return it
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

func titlePinyinLow(title, origTitle string) string {
	p1 := pinyin.SearchTokens(title)
	if origTitle == "" || origTitle == title {
		return p1
	}
	p2 := pinyin.SearchTokens(origTitle)
	if p2 == "" {
		return p1
	}
	if p1 == "" {
		return p2
	}
	return p1 + " " + p2
}

func personSearchLow(tag string) string {
	low := strings.ToLower(tag)
	if py := pinyin.SearchTokens(tag); py != "" {
		return low + " " + py
	}
	return low
}

func stageFromMediaItem(kind string, pos int, it *media.Item) stagedItem {
	sortTitle := it.TitleSort
	if sortTitle == "" {
		sortTitle = it.Title
	}
	watched, inProgress := watchFlags(kind, it.ViewCount, it.ViewOffset, it.LeafCount, it.ViewedLeafCount)
	prog := watchProgressPct(kind, it.ViewCount, it.ViewOffset, it.Duration, it.LeafCount, it.ViewedLeafCount)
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
		title:        it.Title,
		titleSort:    sortTitle,
		titleLow:     strings.ToLower(it.Title),
		origTitleLow: strings.ToLower(it.OriginalTitle),
		pinyinLow:    titlePinyinLow(it.Title, it.OriginalTitle),
		initial:      sortInitial(sortTitle),
		thumb:        it.Thumb,
		art:          it.Art,
		clearLogo:    it.ClearLogo,
		year:         it.Year,
		rating:       bestScalarRating(it.AudienceRating, it.Rating),
		addedAt:      it.AddedAt,
		watched:      watched,
		inProgress:   inProgress,
		progress:     prog,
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
	prog := watchProgressPct(kind, it.ViewCount, it.ViewOffset, it.Duration, it.LeafCount, it.ViewedLeafCount)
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
		title:        it.Title,
		titleSort:    sortTitle,
		titleLow:     strings.ToLower(it.Title),
		origTitleLow: strings.ToLower(it.OriginalTitle),
		pinyinLow:    titlePinyinLow(it.Title, it.OriginalTitle),
		initial:      sortInitial(sortTitle),
		thumb:        it.Thumb,
		art:          it.Art,
		clearLogo:    it.ClearLogo,
		year:         it.Year,
		rating:       bestScalarRating(it.AudienceRating, it.Rating),
		addedAt:      it.AddedAt,
		watched:      watched,
		inProgress:   inProgress,
		progress:     prog,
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
				if st.art == "" && det.Art != "" {
					st.art = det.Art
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
		`INSERT OR REPLACE INTO item_meta(scope,server,kind,key,section,position,rating_key,title,title_sort,title_low,orig_title_low,pinyin_low,initial,thumb,art,clear_logo,year,rating,added_at,watched,in_progress,progress,is_uhd) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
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
			st.title, st.titleSort, st.titleLow, st.origTitleLow, st.pinyinLow, st.initial, st.thumb, st.art, st.clearLogo,
			st.year, st.rating, st.addedAt, st.watched, st.inProgress, st.progress, st.isUHD,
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
func backfillItemIndexes(ctx context.Context, db *sql.DB, onProgress ProgressFunc) error {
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
	_, _ = db.ExecContext(ctx, `PRAGMA cache_size=-64000`)
	defer func() { _, _ = db.Exec(`PRAGMA cache_size=-16000`) }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, lg := range todo {
		if onProgress != nil {
			onProgress(Progress{Stage: "item_index", Percent: (i * 95) / len(todo), Done: i, Total: len(todo)})
		}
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
	if err = tx.Commit(); err != nil {
		return err
	}
	if onProgress != nil {
		onProgress(Progress{Stage: "item_index", Percent: 100, Done: len(todo), Total: len(todo)})
	}
	return nil
}

type lightPerson struct {
	ID     media.FlexInt64 `json:"id"`
	Tag    string          `json:"tag"`
	TagKey string          `json:"tagKey"`
	Thumb  string          `json:"thumb"`
}

func (p lightPerson) identity() string {
	return (media.Person{ID: p.ID, TagKey: p.TagKey, Tag: p.Tag}).Identity()
}

type lightCreditSet struct {
	Role, GuestStar, Director, Writer, Producer []lightPerson
}

func (s *Store) metaGet(ctx context.Context, key string) (string, error) {
	var val string
	err := s.read.QueryRowContext(ctx, `SELECT value FROM meta_state WHERE key=?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

func metaSetTx(ctx context.Context, tx *sql.Tx, key, value string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO meta_state(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *Store) metaSet(ctx context.Context, pairs ...string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i := 0; i+1 < len(pairs); i += 2 {
		if err = metaSetTx(ctx, tx, pairs[i], pairs[i+1]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const creditNamesTriggersSQL = `CREATE TRIGGER IF NOT EXISTS credit_names_ai AFTER INSERT ON credit_names BEGIN INSERT INTO credit_names_fts(rowid, tag_low) VALUES (new.id_seq, new.tag_low); END;
CREATE TRIGGER IF NOT EXISTS credit_names_ad AFTER DELETE ON credit_names BEGIN INSERT INTO credit_names_fts(credit_names_fts, rowid, tag_low) VALUES ('delete', old.id_seq, old.tag_low); END;
CREATE TRIGGER IF NOT EXISTS credit_names_au AFTER UPDATE OF tag_low ON credit_names BEGIN INSERT INTO credit_names_fts(credit_names_fts, rowid, tag_low) VALUES ('delete', old.id_seq, old.tag_low); INSERT INTO credit_names_fts(rowid, tag_low) VALUES (new.id_seq, new.tag_low); END;`

// BackfillCreditNames populates credit_names, credit_names_fts (via native FTS5
// bulk rebuild), and credit_names_short_fts (in resumable 10k-row chunks) for
// upgraded databases without blocking reads or starving writers.
func (s *Store) BackfillCreditNames(ctx context.Context) error {
	return s.BackfillCreditNamesWithProgress(ctx, nil)
}

func (s *Store) BackfillCreditNamesWithProgress(ctx context.Context, onProgress ProgressFunc) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	doneFlag, err := s.metaGet(ctx, "credit_names_backfilled")
	if err != nil {
		return err
	}
	shortOnly := true
	if doneFlag != "1" {
		var hasNames, hasSets int
		if err = s.read.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credit_names LIMIT 1), EXISTS(SELECT 1 FROM credit_sets LIMIT 1)`).Scan(&hasNames, &hasSets); err != nil {
			return err
		}
		if hasSets == 0 {
			return nil
		}
		if hasNames != 0 {
			var maxID int64
			var hasShort int
			if err = s.read.QueryRowContext(ctx, `SELECT COALESCE(MAX(id_seq),0), EXISTS(SELECT 1 FROM credit_names_short_fts LIMIT 1) FROM credit_names`).Scan(&maxID, &hasShort); err != nil {
				return err
			}
			cursor := "0"
			if hasShort != 0 {
				cursor = strconv.FormatInt(maxID, 10)
			}
			if err = s.metaSet(ctx,
				"credit_names_backfilled", "1",
				"short_fts_cursor", cursor,
				"short_fts_target", strconv.FormatInt(maxID, 10),
			); err != nil {
				return err
			}
		} else {
			shortOnly = false
			if err = s.backfillCreditNamesTable(ctx, onProgress); err != nil {
				return err
			}
		}
	}
	if err := s.backfillShortFTS(ctx, shortOnly, onProgress); err != nil {
		return err
	}
	return s.backfillCreditNamesPinyin(ctx, onProgress)
}

func (s *Store) backfillCreditNamesPinyin(ctx context.Context, onProgress ProgressFunc) error {
	pyDone, err := s.metaGet(ctx, "credit_names_pinyin_v1")
	if err != nil || pyDone == "1" {
		return err
	}
	rows, err := s.read.QueryContext(ctx, `SELECT id_seq, tag, tag_low FROM credit_names`)
	if err != nil {
		return err
	}
	type updRow struct {
		id     int64
		newLow string
		grams  string
	}
	var updates []updRow
	for rows.Next() {
		var id int64
		var tag, oldLow string
		if err = rows.Scan(&id, &tag, &oldLow); err != nil {
			rows.Close()
			return err
		}
		wantLow := personSearchLow(tag)
		if wantLow != oldLow {
			updates = append(updates, updRow{
				id:     id,
				newLow: wantLow,
				grams:  shortSearchGrams(wantLow),
			})
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(updates) == 0 {
		return s.metaSet(ctx, "credit_names_pinyin_v1", "1")
	}
	total := len(updates)
	if onProgress != nil {
		onProgress(Progress{Stage: "credit_index", Percent: 5, Done: 0, Total: total})
	}
	if _, err = s.db.ExecContext(ctx, `DROP TRIGGER IF EXISTS credit_names_au`); err != nil {
		return err
	}
	restoreTrigger := func() error {
		_, e := s.db.ExecContext(context.Background(), creditNamesTriggersSQL)
		return e
	}
	const chunk = 2500
	for start := 0; start < total; start += chunk {
		if err = s.YieldBackground(ctx); err != nil {
			_ = restoreTrigger()
			return err
		}
		part := updates[start:min(start+chunk, total)]
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			_ = restoreTrigger()
			return err
		}
		updStmt, err := tx.PrepareContext(ctx, `UPDATE credit_names SET tag_low=? WHERE id_seq=?`)
		if err != nil {
			tx.Rollback()
			_ = restoreTrigger()
			return err
		}
		delShort, err := tx.PrepareContext(ctx, `DELETE FROM credit_names_short_fts WHERE rowid=?`)
		if err != nil {
			updStmt.Close()
			tx.Rollback()
			_ = restoreTrigger()
			return err
		}
		insShort, err := tx.PrepareContext(ctx, `INSERT INTO credit_names_short_fts(rowid, grams) VALUES(?, ?)`)
		if err != nil {
			delShort.Close()
			updStmt.Close()
			tx.Rollback()
			_ = restoreTrigger()
			return err
		}
		for _, u := range part {
			if _, err = updStmt.ExecContext(ctx, u.newLow, u.id); err != nil {
				break
			}
			if _, err = delShort.ExecContext(ctx, u.id); err != nil {
				break
			}
			if u.grams != "" {
				if _, err = insShort.ExecContext(ctx, u.id, u.grams); err != nil {
					break
				}
			}
		}
		insShort.Close()
		delShort.Close()
		updStmt.Close()
		if err != nil {
			tx.Rollback()
			_ = restoreTrigger()
			return err
		}
		if err = tx.Commit(); err != nil {
			_ = restoreTrigger()
			return err
		}
		done := min(start+chunk, total)
		if onProgress != nil {
			onProgress(Progress{Stage: "credit_index", Percent: 5 + (done*80)/total, Done: done, Total: total})
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		_ = restoreTrigger()
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO credit_names_fts(credit_names_fts) VALUES('rebuild');`+creditNamesTriggersSQL); err != nil {
		tx.Rollback()
		_ = restoreTrigger()
		return err
	}
	if err = metaSetTx(ctx, tx, "credit_names_pinyin_v1", "1"); err != nil {
		tx.Rollback()
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if onProgress != nil {
		onProgress(Progress{Stage: "credit_index", Percent: 100, Done: total, Total: total})
	}
	return nil
}

func (s *Store) backfillCreditNamesTable(ctx context.Context, onProgress ProgressFunc) error {
	// Phase A1 (read-only, zero write lock): scan credit_sets, deduplicate, and sort.
	var totalSets int
	_ = s.read.QueryRowContext(ctx, `SELECT COUNT(*) FROM credit_sets`).Scan(&totalSets)
	if onProgress != nil {
		onProgress(Progress{Stage: "credit_index", Percent: 1, Done: 0, Total: totalSets})
	}
	rows, err := s.read.QueryContext(ctx, `SELECT scope, server, data FROM credit_sets`)
	if err != nil {
		return err
	}
	type personKey struct{ scope, server, id string }
	type personVal struct {
		tag, tagLow, tagKey, thumb string
		pid                        int64
	}
	people := make(map[personKey]personVal, 16384)
	scanned := 0
	for rows.Next() {
		scanned++
		if scanned&511 == 0 {
			if err = ctx.Err(); err != nil {
				rows.Close()
				return err
			}
			if onProgress != nil && totalSets > 0 {
				pct := 1 + (scanned*24)/totalSets
				if pct > 25 {
					pct = 25
				}
				onProgress(Progress{Stage: "credit_index", Percent: pct, Done: scanned, Total: totalSets})
			}
		}
		var scope, server string
		var raw []byte
		if err = rows.Scan(&scope, &server, &raw); err != nil {
			rows.Close()
			return err
		}
		var cs lightCreditSet
		if err = json.Unmarshal(raw, &cs); err != nil {
			rows.Close()
			return err
		}
		for _, grp := range [][]lightPerson{cs.Role, cs.Director, cs.Writer, cs.GuestStar, cs.Producer} {
			for _, p := range grp {
				if p.Tag == "" {
					continue
				}
				k := personKey{scope: scope, server: server, id: p.identity()}
				if cur, ok := people[k]; ok {
					if cur.thumb == "" && p.Thumb != "" {
						cur.thumb = p.Thumb
						people[k] = cur
					}
					continue
				}
				people[k] = personVal{
					tag:    p.Tag,
					tagLow: personSearchLow(p.Tag),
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
		return s.metaSet(ctx, "credit_names_backfilled", "1", "credit_names_pinyin_v1", "1", "short_fts_cursor", "0", "short_fts_target", "0")
	}

	type personRow struct {
		scope, server, id          string
		tag, tagLow, tagKey, thumb string
		pid                        int64
	}
	ordered := make([]personRow, 0, len(people))
	for k, v := range people {
		ordered = append(ordered, personRow{
			scope: k.scope, server: k.server, id: k.id,
			tag: v.tag, tagLow: v.tagLow, pid: v.pid, tagKey: v.tagKey, thumb: v.thumb,
		})
	}
	people = nil // release map memory before sorting & bulk write
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].scope != ordered[j].scope {
			return ordered[i].scope < ordered[j].scope
		}
		if ordered[i].server != ordered[j].server {
			return ordered[i].server < ordered[j].server
		}
		return ordered[i].id < ordered[j].id
	})
	if err = ctx.Err(); err != nil {
		return err
	}

	// Phase A2 (bulk sequential write + native FTS5 'rebuild' without per-row triggers).
	_, _ = s.db.ExecContext(ctx, `PRAGMA cache_size=-64000`)
	defer func() { _, _ = s.db.Exec(`PRAGMA cache_size=-16000`) }()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var prevMax int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id_seq),0) FROM credit_names`).Scan(&prevMax); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS credit_names_ai; DROP TRIGGER IF EXISTS credit_names_ad; DROP TRIGGER IF EXISTS credit_names_au;`); err != nil {
		return err
	}
	const batchSize = 100
	fullSQL := `INSERT OR IGNORE INTO credit_names(scope,server,person,tag,tag_low,pid,tag_key,thumb) VALUES ` +
		strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?),", batchSize), ",")
	fullStmt, err := tx.PrepareContext(ctx, fullSQL)
	if err != nil {
		return err
	}
	defer fullStmt.Close()
	args := make([]any, 0, batchSize*8)
	for start := 0; start < len(ordered); start += batchSize {
		if err = ctx.Err(); err != nil {
			return err
		}
		part := ordered[start:min(start+batchSize, len(ordered))]
		args = args[:0]
		for _, r := range part {
			args = append(args, r.scope, r.server, r.id, r.tag, r.tagLow, r.pid, r.tagKey, r.thumb)
		}
		if len(part) == batchSize {
			if _, err = fullStmt.ExecContext(ctx, args...); err != nil {
				return err
			}
		} else {
			tailSQL := `INSERT OR IGNORE INTO credit_names(scope,server,person,tag,tag_low,pid,tag_key,thumb) VALUES ` +
				strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?,?),", len(part)), ",")
			if _, err = tx.ExecContext(ctx, tailSQL, args...); err != nil {
				return err
			}
		}
		if onProgress != nil && (start/batchSize)%10 == 0 {
			written := start + len(part)
			pct := 25 + (written*30)/len(ordered)
			onProgress(Progress{Stage: "credit_index", Percent: pct, Done: written, Total: len(ordered)})
		}
	}
	if onProgress != nil {
		onProgress(Progress{Stage: "credit_index", Percent: 58, Done: len(ordered), Total: len(ordered)})
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO credit_names_fts(credit_names_fts) VALUES('rebuild')`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, creditNamesTriggersSQL); err != nil {
		return err
	}
	var newMax int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id_seq),0) FROM credit_names`).Scan(&newMax); err != nil {
		return err
	}
	if err = metaSetTx(ctx, tx, "credit_names_backfilled", "1"); err != nil {
		return err
	}
	if err = metaSetTx(ctx, tx, "credit_names_pinyin_v1", "1"); err != nil {
		return err
	}
	if err = metaSetTx(ctx, tx, "short_fts_cursor", strconv.FormatInt(prevMax, 10)); err != nil {
		return err
	}
	if err = metaSetTx(ctx, tx, "short_fts_target", strconv.FormatInt(newMax, 10)); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if onProgress != nil {
		onProgress(Progress{Stage: "credit_index", Percent: 65, Done: 0, Total: int(newMax)})
	}
	return nil
}

func (s *Store) backfillShortFTS(ctx context.Context, shortOnly bool, onProgress ProgressFunc) error {
	curStr, err := s.metaGet(ctx, "short_fts_cursor")
	if err != nil {
		return err
	}
	tgtStr, err := s.metaGet(ctx, "short_fts_target")
	if err != nil {
		return err
	}
	cursor, _ := strconv.ParseInt(curStr, 10, 64)
	target, _ := strconv.ParseInt(tgtStr, 10, 64)
	if target <= 0 || cursor >= target {
		return nil
	}
	basePct, spanPct := 65, 34
	if shortOnly {
		basePct, spanPct = 1, 98
	}
	if onProgress != nil {
		pct := basePct + int((cursor*int64(spanPct))/target)
		onProgress(Progress{Stage: "credit_index", Percent: pct, Done: int(cursor), Total: int(target)})
	}
	_, _ = s.db.ExecContext(ctx, `PRAGMA cache_size=-64000`)
	defer func() { _, _ = s.db.Exec(`PRAGMA cache_size=-16000`) }()

	type gramRow struct {
		id    int64
		grams string
	}
	const chunkRows = 10000
	const batchSize = 100
	fullSQL := `INSERT INTO credit_names_short_fts(rowid, grams) VALUES ` +
		strings.TrimSuffix(strings.Repeat("(?,?),", batchSize), ",")
	for cursor < target {
		if err = ctx.Err(); err != nil {
			return err
		}
		rows, err := s.read.QueryContext(ctx,
			`SELECT id_seq, tag_low FROM credit_names WHERE id_seq > ? AND id_seq <= ? ORDER BY id_seq LIMIT ?`,
			cursor, target, chunkRows,
		)
		if err != nil {
			return err
		}
		var batch []gramRow
		var lastID int64
		for rows.Next() {
			var id int64
			var low string
			if err = rows.Scan(&id, &low); err != nil {
				rows.Close()
				return err
			}
			lastID = id
			if g := shortSearchGrams(low); g != "" {
				batch = append(batch, gramRow{id: id, grams: g})
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if lastID == 0 {
			if err = s.metaSet(ctx, "short_fts_cursor", strconv.FormatInt(target, 10)); err != nil {
				return err
			}
			if onProgress != nil {
				onProgress(Progress{Stage: "credit_index", Percent: 100, Done: int(target), Total: int(target)})
			}
			return nil
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		fullStmt, err := tx.PrepareContext(ctx, fullSQL)
		if err != nil {
			tx.Rollback()
			return err
		}
		args := make([]any, 0, batchSize*2)
		for start := 0; start < len(batch); start += batchSize {
			part := batch[start:min(start+batchSize, len(batch))]
			args = args[:0]
			for _, g := range part {
				args = append(args, g.id, g.grams)
			}
			var execErr error
			if len(part) == batchSize {
				_, execErr = fullStmt.ExecContext(ctx, args...)
			} else {
				tailSQL := `INSERT INTO credit_names_short_fts(rowid, grams) VALUES ` +
					strings.TrimSuffix(strings.Repeat("(?,?),", len(part)), ",")
				_, execErr = tx.ExecContext(ctx, tailSQL, args...)
			}
			if execErr != nil {
				// Fallback if a concurrent SaveCredits renamed a rowid inside this range.
				for _, g := range part {
					if _, e := tx.ExecContext(ctx, `DELETE FROM credit_names_short_fts WHERE rowid=?`, g.id); e != nil {
						fullStmt.Close()
						tx.Rollback()
						return e
					}
					if _, e := tx.ExecContext(ctx, `INSERT INTO credit_names_short_fts(rowid, grams) VALUES(?, ?)`, g.id, g.grams); e != nil {
						fullStmt.Close()
						tx.Rollback()
						return e
					}
				}
			}
		}
		fullStmt.Close()
		if err = metaSetTx(ctx, tx, "short_fts_cursor", strconv.FormatInt(lastID, 10)); err != nil {
			tx.Rollback()
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		cursor = lastID
		if onProgress != nil {
			pct := basePct + int((cursor*int64(spanPct))/target)
			if pct > 99 {
				pct = 99
			}
			onProgress(Progress{Stage: "credit_index", Percent: pct, Done: int(cursor), Total: int(target)})
		}
	}
	_, _ = s.db.ExecContext(ctx, `PRAGMA optimize=0x10002`)
	if onProgress != nil {
		onProgress(Progress{Stage: "credit_index", Percent: 100, Done: int(target), Total: int(target)})
	}
	return nil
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
// via the items_rating_cov covering index in one round-trip, restricted to
// active synced sections when sections is non-empty.
func loadItemsByKeysTx(ctx context.Context, tx *sql.Tx, scope, server, kind string, sections, keys []string) ([]media.Item, error) {
	if len(keys) == 0 {
		return []media.Item{}, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",")
	secClause := ""
	if len(sections) > 0 {
		secClause = fmt.Sprintf(" AND l.section IN (%s)", strings.TrimSuffix(strings.Repeat("?,", len(sections)), ","))
	}
	var query string
	args := make([]any, 0, 3+len(keys)+len(sections))
	args = append(args, scope, server)
	if kind != "" {
		query = fmt.Sprintf(`SELECT i.rating_key, i.data
 FROM items i
 JOIN lists l USING(scope,server,kind,key,generation)
 WHERE i.scope=? AND i.server=? AND i.kind=? AND i.rating_key IN (%s)%s`, placeholders, secClause)
		args = append(args, kind)
	} else {
		query = fmt.Sprintf(`SELECT i.rating_key, i.data
 FROM items i
 JOIN lists l USING(scope,server,kind,key,generation)
 WHERE i.scope=? AND i.server=? AND i.kind IN ('movie','show') AND i.rating_key IN (%s)%s`, placeholders, secClause)
	}
	for _, k := range keys {
		args = append(args, k)
	}
	for _, sec := range sections {
		args = append(args, sec)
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

// loadMetaCardsByKeysTx builds slim media.Item poster cards directly from
// item_meta via item_meta_rating, restricted to active synced sections.
func loadMetaCardsByKeysTx(ctx context.Context, tx *sql.Tx, scope, server, kind string, sections, keys []string) ([]media.Item, error) {
	if len(keys) == 0 {
		return []media.Item{}, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",")
	secClause := ""
	if len(sections) > 0 {
		secClause = fmt.Sprintf(" AND section IN (%s)", strings.TrimSuffix(strings.Repeat("?,", len(sections)), ","))
	}
	var query string
	args := make([]any, 0, 3+len(keys)+len(sections))
	args = append(args, scope, server)
	if kind != "" {
		query = fmt.Sprintf(`SELECT kind, rating_key, title, thumb, art, clear_logo, year, rating, watched, progress
 FROM item_meta
 WHERE scope=? AND server=? AND kind=? AND rating_key IN (%s)%s`, placeholders, secClause)
		args = append(args, kind)
	} else {
		query = fmt.Sprintf(`SELECT kind, rating_key, title, thumb, art, clear_logo, year, rating, watched, progress
 FROM item_meta
 WHERE scope=? AND server=? AND kind IN ('movie','show') AND rating_key IN (%s)%s`, placeholders, secClause)
	}
	for _, k := range keys {
		args = append(args, k)
	}
	for _, sec := range sections {
		args = append(args, sec)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byKey := make(map[string]media.Item, len(keys))
	for rows.Next() {
		var knd, rk, title, thumb, art, clearLogo string
		var year, watched, prog int
		var rating float64
		if err = rows.Scan(&knd, &rk, &title, &thumb, &art, &clearLogo, &year, &rating, &watched, &prog); err != nil {
			return nil, err
		}
		if _, exists := byKey[rk]; exists {
			continue
		}
		byKey[rk] = metaCardItem(knd, rk, title, thumb, art, clearLogo, year, rating, watched, prog)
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
