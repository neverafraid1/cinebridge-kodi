package syncer

import (
	"context"
	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
	"time"
)

type CreditSource interface {
	Credits(context.Context, media.Server, []string) ([]media.Item, error)
}

// Run after publishing lists, on a single cancellable worker. Prioritize
// top-level titles before the much larger population of individual episodes.
func SyncCredits(ctx context.Context, api CreditSource, db *store.Store, scope string, srv media.Server) error {
	server := srv.ClientIdentifier
	selected, _, err := db.Selection(ctx, scope, server)
	if err != nil || selected != nil && len(selected) == 0 {
		return err
	}
	_, sections, err := db.Libraries(ctx, scope, server)
	if err != nil {
		return err
	}
	for _, kind := range []string{"show", "movie", "episode", "season"} {
		for _, section := range sections {
			if !selected.Includes(section.Key) || (kind == "movie" && section.Type != "movie") || (kind != "movie" && section.Type != "show") {
				continue
			}
			keys, err := db.MissingCredits(ctx, scope, server, kind, section.Key)
			if err != nil {
				return err
			}
			for len(keys) > 0 {
				n := min(len(keys), media.CreditBatch)
				rows, err := api.Credits(ctx, srv, keys[:n])
				if err != nil {
					return err
				}
				for _, row := range rows {
					if row.Type != kind {
						return media.ErrUnavailable
					}
				}
				if err = db.SaveCredits(ctx, scope, server, rows); err != nil {
					return err
				}
				keys = keys[n:]
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(350 * time.Millisecond):
				}
			}
		}
	}
	return db.PruneCredits(ctx, scope, server)
}
