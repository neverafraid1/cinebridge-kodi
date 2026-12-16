package plex

import (
	"context"
	"strings"
)

// Section listings omit most credits. A comma-separated metadata request
// returns full credits without opening each title separately.
func (a API) Credits(ctx context.Context, s Server, keys []string) ([]Item, error) {
	if len(keys) == 0 || len(keys) > CreditBatch {
		return nil, ErrUnavailable
	}
	requested := map[string]bool{}
	for _, key := range keys {
		if !validKey(key) || requested[key] {
			return nil, ErrUnavailable
		}
		requested[key] = true
	}
	c, _, err := a.media(ctx, s, "/library/metadata/"+strings.Join(keys, ",")+"?excludeElements=Genre,Country,Guid,Label,Collection,Chapter", nil)
	if err != nil {
		return nil, err
	}
	for i := range c.Metadata {
		row := &c.Metadata[i]
		if !requested[row.RatingKey] {
			return nil, ErrUnavailable
		}
		delete(requested, row.RatingKey)
		for _, group := range row.CreditGroups() {
			for j := range group {
				if !ValidImagePath(group[j].Thumb) {
					group[j].Thumb = ""
				}
			}
		}
	}
	if len(requested) > 0 {
		return nil, ErrUnavailable
	}
	return c.Metadata, nil
}
