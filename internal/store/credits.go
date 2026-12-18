package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
)

// A repeated series cast is stored once, even for hundreds of episodes.
type details struct {
	Ratings                          []media.Rating
	RatingImage, AudienceRatingImage string
	Media                            []media.MediaInfo
	ClearLogo                        string `json:"ClearLogo,omitempty"`
	Art                              string `json:"Art,omitempty"`
}
type creditSet struct{ Role, GuestStar, Director, Writer, Producer []media.Person }

func (s *Store) SaveCredits(ctx context.Context, scope, server string, items []media.Item) error {
	if scope == "" || server == "" {
		return ErrMissing
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	add, err := tx.PrepareContext(ctx, "INSERT OR IGNORE INTO credit_people VALUES(?,?,?,?)")
	if err != nil {
		return err
	}
	defer add.Close()
	lookupName, err := tx.PrepareContext(ctx, `SELECT id_seq, tag_low, thumb FROM credit_names WHERE scope=? AND server=? AND person=?`)
	if err != nil {
		return err
	}
	defer lookupName.Close()
	insName, err := tx.PrepareContext(ctx, `INSERT INTO credit_names(scope,server,person,tag,tag_low,pid,tag_key,thumb) VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer insName.Close()
	updName, err := tx.PrepareContext(ctx, `UPDATE credit_names SET tag=?, tag_low=?, thumb=CASE WHEN ?<>'' THEN ? ELSE thumb END WHERE id_seq=?`)
	if err != nil {
		return err
	}
	defer updName.Close()
	delShort, err := tx.PrepareContext(ctx, `DELETE FROM credit_names_short_fts WHERE rowid=?`)
	if err != nil {
		return err
	}
	defer delShort.Close()
	insShort, err := tx.PrepareContext(ctx, `INSERT INTO credit_names_short_fts(rowid, grams) VALUES(?, ?)`)
	if err != nil {
		return err
	}
	defer insShort.Close()
	insTag, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO item_tags(scope,server,kind,section,tag_type,tag,rating_key,year,rating,position) VALUES(?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer insTag.Close()

	upsertPersonName := func(p media.Person) error {
		if p.Tag == "" {
			return nil
		}
		id := p.Identity()
		low := personSearchLow(p.Tag)
		var idSeq int64
		var oldLow, oldThumb string
		qErr := lookupName.QueryRowContext(ctx, scope, server, id).Scan(&idSeq, &oldLow, &oldThumb)
		if qErr == sql.ErrNoRows {
			res, e := insName.ExecContext(ctx, scope, server, id, p.Tag, low, int64(p.ID), p.TagKey, p.Thumb)
			if e != nil {
				return e
			}
			if idSeq, e = res.LastInsertId(); e == nil && idSeq > 0 {
				if grams := shortSearchGrams(low); grams != "" {
					if _, e = insShort.ExecContext(ctx, idSeq, grams); e != nil {
						return e
					}
				}
			}
			return nil
		}
		if qErr != nil {
			return qErr
		}
		if oldLow == low && (p.Thumb == "" || oldThumb != "") {
			return nil
		}
		if _, e := updName.ExecContext(ctx, p.Tag, low, p.Thumb, p.Thumb, idSeq); e != nil {
			return e
		}
		if oldLow != low {
			if _, e := delShort.ExecContext(ctx, idSeq); e != nil {
				return e
			}
			if grams := shortSearchGrams(low); grams != "" {
				if _, e := insShort.ExecContext(ctx, idSeq, grams); e != nil {
					return e
				}
			}
		}
		return nil
	}

	for _, i := range items {
		work := i.RatingKey
		switch i.Type {
		case "season":
			work = i.ParentRatingKey
		case "episode":
			work = i.GrandparentRatingKey
		case "movie", "show":
		default:
			continue
		}
		if work == "" || i.RatingKey == "" {
			continue
		}
		data, e := json.Marshal(creditSet{i.Role, i.GuestStar, i.Director, i.Writer, i.Producer})
		if e != nil {
			return e
		}
		hash := sha256.Sum256(data)
		res, e := tx.ExecContext(ctx, "INSERT OR IGNORE INTO credit_sets VALUES(?,?,?,?)", scope, server, hash[:], data)
		if e != nil {
			return e
		}
		isNewSet, _ := res.RowsAffected()
		for _, group := range i.CreditGroups() {
			for _, person := range group {
				if person.Tag == "" {
					continue
				}
				if isNewSet > 0 {
					if _, e = add.ExecContext(ctx, scope, server, person.Identity(), hash[:]); e != nil {
						return e
					}
				}
				if e = upsertPersonName(person); e != nil {
					return e
				}
			}
		}
		extra, e := json.Marshal(details{i.Ratings, i.RatingImage, i.AudienceRatingImage, i.Media, i.ClearLogo, i.Art})
		if e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "INSERT OR REPLACE INTO credit_items VALUES(?,?,?,?,?,?,?)", scope, server, i.RatingKey, i.UpdatedAt, work, hash[:], extra); e != nil {
			return e
		}

		// Sync enriched directors, top-4 actors, 4K flag, and ClearLogo into
		// item_meta and item_tags for active top-level movies and shows.
		if i.Type == "movie" || i.Type == "show" {
			isUHD := 0
			for _, m := range i.Media {
				if m.Height >= 2160 || m.Width >= 3800 {
					isUHD = 1
					break
				}
			}
			mrows, e := tx.QueryContext(ctx, `SELECT key, section, position, year, rating FROM item_meta WHERE scope=? AND server=? AND kind=? AND rating_key=?`,
				scope, server, i.Type, i.RatingKey)
			if e != nil {
				return e
			}
			type metaLoc struct {
				key, sec string
				pos      int
				year     int
				rating   float64
			}
			var locs []metaLoc
			for mrows.Next() {
				var loc metaLoc
				if e = mrows.Scan(&loc.key, &loc.sec, &loc.pos, &loc.year, &loc.rating); e != nil {
					mrows.Close()
					return e
				}
				locs = append(locs, loc)
			}
			if e = mrows.Err(); e != nil {
				mrows.Close()
				return e
			}
			mrows.Close()
			for _, loc := range locs {
				if isUHD == 1 || i.ClearLogo != "" || i.Art != "" {
					if _, e = tx.ExecContext(ctx,
						`UPDATE item_meta SET is_uhd=CASE WHEN ?=1 THEN 1 ELSE is_uhd END, clear_logo=CASE WHEN clear_logo='' AND ?<>'' THEN ? ELSE clear_logo END, art=CASE WHEN art='' AND ?<>'' THEN ? ELSE art END WHERE scope=? AND server=? AND kind=? AND key=? AND position=?`,
						isUHD, i.ClearLogo, i.ClearLogo, i.Art, i.Art, scope, server, i.Type, loc.key, loc.pos); e != nil {
						return e
					}
				}
				for _, d := range i.Director {
					if d.Tag != "" {
						if _, e = insTag.ExecContext(ctx, scope, server, i.Type, loc.sec, "director", d.Tag, i.RatingKey, loc.year, loc.rating, loc.pos); e != nil {
							return e
						}
					}
				}
				for idx, a := range i.Role {
					if idx >= 4 {
						break
					}
					if a.Tag != "" {
						if _, e = insTag.ExecContext(ctx, scope, server, i.Type, loc.sec, "actor", a.Tag, i.RatingKey, loc.year, loc.rating, loc.pos); e != nil {
							return e
						}
					}
				}
			}
		}
	}
	return tx.Commit()
}

// Join by rating key, never response order. A single read covers the page.
func (s *Store) AttachCredits(ctx context.Context, scope, server string, items []media.Item) error {
	if len(items) == 0 {
		return nil
	}
	args := []any{scope, server}
	for _, i := range items {
		args = append(args, i.RatingKey)
	}
	rows, err := s.read.QueryContext(ctx, `SELECT rating_key,digest,data,details FROM credit_items JOIN credit_sets USING(scope,server,digest)
 WHERE scope=? AND server=? AND rating_key IN (?`+strings.Repeat(",?", len(items)-1)+")", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	// Memoize decoded credit sets by digest so a 50-episode page decodes shared cast once,
	// while cloning Person slices per item so in-place URL decoration never mutates siblings.
	decoded := map[string]creditSet{}
	byKey := make(map[string][]int, len(items))
	for j := range items {
		byKey[items[j].RatingKey] = append(byKey[items[j].RatingKey], j)
	}
	for rows.Next() {
		var key string
		var digest, b, extra []byte
		if err = rows.Scan(&key, &digest, &b, &extra); err != nil {
			return err
		}
		idxs := byKey[key]
		if len(idxs) == 0 {
			continue
		}
		var d details
		if err = json.Unmarshal(extra, &d); err != nil {
			return err
		}
		c, ok := decoded[string(digest)]
		if !ok {
			if err = json.Unmarshal(b, &c); err != nil {
				return err
			}
			decoded[string(digest)] = c
		}
		for _, j := range idxs {
			i := &items[j]
			i.FullCredits = true
			if len(d.Ratings) > 0 {
				i.Ratings = slices.Clone(d.Ratings)
			}
			if d.RatingImage != "" {
				i.RatingImage = d.RatingImage
			}
			if d.AudienceRatingImage != "" {
				i.AudienceRatingImage = d.AudienceRatingImage
			}
			if len(d.Media) > 0 {
				i.Media = slices.Clone(d.Media)
			}
			if i.ClearLogo == "" && d.ClearLogo != "" {
				i.ClearLogo = d.ClearLogo
			}
			if i.Art == "" && d.Art != "" {
				i.Art = d.Art
			}
			i.Role = slices.Clone(c.Role)
			i.GuestStar = slices.Clone(c.GuestStar)
			i.Director = slices.Clone(c.Director)
			i.Writer = slices.Clone(c.Writer)
			i.Producer = slices.Clone(c.Producer)
		}
	}
	return rows.Err()
}

func (s *Store) MissingCredits(ctx context.Context, scope, server, kind, section string) ([]string, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT DISTINCT i.rating_key FROM lists l CROSS JOIN items i USING(scope,server,kind,key,generation)
 LEFT JOIN credit_items c USING(scope,server,rating_key)
 WHERE l.scope=? AND l.server=? AND l.kind=? AND l.section=? AND
 (c.updated IS NULL OR c.updated<coalesce(i.data->>'updatedAt',0))`, scope, server, kind, section)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err = rows.Scan(&k); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func (s *Store) PruneCredits(ctx context.Context, scope, server string) error {
	if err := s.YieldBackground(ctx); err != nil {
		return err
	}
	// Fast read-only preflight on s.read: 99% of sync passes delete zero items,
	// so avoid acquiring the single SQLite write lock or touching disk at all.
	var hasOrphans int
	preflightErr := s.read.QueryRowContext(ctx, `SELECT
  EXISTS(SELECT 1 FROM credit_items AS c WHERE scope=? AND server=? AND NOT EXISTS
   (SELECT 1 FROM items i JOIN lists l USING(scope,server,kind,key,generation)
    WHERE i.scope=c.scope AND i.server=c.server AND i.rating_key=c.rating_key) LIMIT 1)
  OR EXISTS(SELECT 1 FROM credit_sets AS c WHERE scope=? AND server=? AND NOT EXISTS
   (SELECT 1 FROM credit_items i WHERE i.scope=c.scope AND i.server=c.server AND i.digest=c.digest) LIMIT 1)
  OR EXISTS(SELECT 1 FROM credit_people AS c WHERE scope=? AND server=? AND NOT EXISTS
   (SELECT 1 FROM credit_sets i WHERE i.scope=c.scope AND i.server=c.server AND i.digest=c.digest) LIMIT 1)
  OR EXISTS(SELECT 1 FROM credit_names AS c WHERE scope=? AND server=? AND NOT EXISTS
   (SELECT 1 FROM credit_people p WHERE p.scope=c.scope AND p.server=c.server AND p.person=c.person) LIMIT 1)`,
		scope, server, scope, server, scope, server, scope, server).Scan(&hasOrphans)
	if preflightErr == nil && hasOrphans == 0 {
		return nil
	}
	for _, q := range []string{
		`DELETE FROM credit_items AS c WHERE scope=? AND server=? AND NOT EXISTS
 (SELECT 1 FROM items i JOIN lists l USING(scope,server,kind,key,generation)
 WHERE i.scope=c.scope AND i.server=c.server AND i.rating_key=c.rating_key)`,
		`DELETE FROM credit_sets AS c WHERE scope=? AND server=? AND NOT EXISTS
 (SELECT 1 FROM credit_items i WHERE i.scope=c.scope AND i.server=c.server AND i.digest=c.digest)`,
		`DELETE FROM credit_people AS c WHERE scope=? AND server=? AND NOT EXISTS
 (SELECT 1 FROM credit_sets i WHERE i.scope=c.scope AND i.server=c.server AND i.digest=c.digest)`,
		`DELETE FROM credit_names_short_fts WHERE rowid IN (
 SELECT id_seq FROM credit_names WHERE scope=? AND server=? AND NOT EXISTS
 (SELECT 1 FROM credit_people p WHERE p.scope=credit_names.scope AND p.server=credit_names.server AND p.person=credit_names.person))`,
		`DELETE FROM credit_names WHERE scope=? AND server=? AND NOT EXISTS
 (SELECT 1 FROM credit_people p WHERE p.scope=credit_names.scope AND p.server=credit_names.server AND p.person=credit_names.person)`,
	} {
		if err := s.YieldBackground(ctx); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, q, scope, server); err != nil {
			return err
		}
	}
	return nil
}
