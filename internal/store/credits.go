package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"strings"
)

// A repeated series cast is stored once, even for hundreds of episodes.
type details struct {
	Ratings                          []media.Rating
	RatingImage, AudienceRatingImage string
	Media                            []media.MediaInfo
	ClearLogo                        string `json:"ClearLogo,omitempty"`
}
type creditSet struct{ Role, GuestStar, Director, Writer, Producer []media.Person }

func (s *Store) SaveCredits(ctx context.Context, scope, server string, items []media.Item) error {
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
	if scope == "" || server == "" {
		return ErrMissing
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
		if n, _ := res.RowsAffected(); n > 0 {
			for _, group := range i.CreditGroups() {
				for _, person := range group {
					if person.Tag == "" {
						continue
					}
					if _, e = add.ExecContext(ctx, scope, server, person.Identity(), hash[:]); e != nil {
						return e
					}
				}
			}
		}
		extra, e := json.Marshal(details{i.Ratings, i.RatingImage, i.AudienceRatingImage, i.Media, i.ClearLogo})
		if e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "INSERT OR REPLACE INTO credit_items VALUES(?,?,?,?,?,?,?)", scope, server, i.RatingKey, i.UpdatedAt, work, hash[:], extra); e != nil {
			return e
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
	// Memoize decoded credit sets by digest so a 50-episode page decodes shared cast once.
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
				i.Ratings = d.Ratings
			}
			if d.RatingImage != "" {
				i.RatingImage = d.RatingImage
			}
			if d.AudienceRatingImage != "" {
				i.AudienceRatingImage = d.AudienceRatingImage
			}
			if len(d.Media) > 0 {
				i.Media = d.Media
			}
			if i.ClearLogo == "" && d.ClearLogo != "" {
				i.ClearLogo = d.ClearLogo
			}
			i.Role, i.GuestStar, i.Director, i.Writer, i.Producer = c.Role, c.GuestStar, c.Director, c.Writer, c.Producer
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM credit_items AS c WHERE scope=? AND server=? AND NOT EXISTS
 (SELECT 1 FROM items i JOIN lists l USING(scope,server,kind,key,generation)
 WHERE i.scope=c.scope AND i.server=c.server AND i.rating_key=c.rating_key)`,
		`DELETE FROM credit_sets AS c WHERE scope=? AND server=? AND NOT EXISTS
 (SELECT 1 FROM credit_items i WHERE i.scope=c.scope AND i.server=c.server AND i.digest=c.digest)`,
		`DELETE FROM credit_people AS c WHERE scope=? AND server=? AND NOT EXISTS
 (SELECT 1 FROM credit_sets i WHERE i.scope=c.scope AND i.server=c.server AND i.digest=c.digest)`,
	} {
		if _, err = tx.ExecContext(ctx, q, scope, server); err != nil {
			return err
		}
	}
	return tx.Commit()
}
