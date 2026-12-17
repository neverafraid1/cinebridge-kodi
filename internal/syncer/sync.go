// Package syncer incrementally builds independent catalogue lists.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/store"
)

type Source interface {
	Sections(context.Context, media.Server) ([]media.Section, error)
	Page(context.Context, media.Server, media.Query) (media.Page, error)
}
type Stats struct {
	Lists, Items  int
	Percent       int
	Section       string
	SectionsDone  int
	SectionsTotal int
}
type task struct{ kind, key, section string }

// Run commits each completed list independently. A partial list never replaces
// the last complete version, even if the server fails halfway through a scan.
func Run(ctx context.Context, src Source, db *store.Store, scope string, srv media.Server) (Stats, error) {
	return RunProgress(ctx, src, db, scope, srv, nil)
}
func RunProgress(ctx context.Context, src Source, db *store.Store, scope string, srv media.Server, observe func(Stats)) (Stats, error) {
	return Refresh(ctx, src, db, scope, srv, nil, observe)
}

// A nil batch runs periodic reconciliation. A deletion requires a full
// snapshot of the affected library because updated-at queries omit tombstones.
func Refresh(ctx context.Context, src Source, db *store.Store, scope string, srv media.Server, batch map[string]bool, observe func(Stats)) (Stats, error) {
	var stats Stats
	selected, _, err := db.Selection(ctx, scope, srv.ClientIdentifier)
	if err != nil || selected != nil && len(selected) == 0 {
		return stats, err
	}
	sections, err := src.Sections(ctx, srv)
	if errors.Is(err, media.ErrUnauthorized) {
		if e := db.SaveLibraries(ctx, scope, srv.ClientIdentifier, "", nil); e != nil {
			return stats, e
		}
	}
	if err != nil {
		return stats, err
	}
	if err := db.SaveLibraries(ctx, scope, srv.ClientIdentifier, srv.Name, sections); err != nil {
		return stats, err
	}
	refreshing := false
	var workSections []media.Section
	for _, section := range sections {
		if !selected.Includes(section.Key) || section.Type != "movie" && section.Type != "show" {
			continue
		}
		_, requested := batch[section.Key]
		_, all := batch[""]
		if batch != nil && !requested && !all {
			continue
		}
		if section.Refreshing {
			refreshing = true
			continue
		}
		workSections = append(workSections, section)
	}
	stats.SectionsTotal = len(workSections)
	emitSectionFrac := func(doneSec int, title string, frac float64) {
		if observe == nil || stats.SectionsTotal == 0 {
			return
		}
		if frac < 0 {
			frac = 0
		} else if frac > 1 {
			frac = 1
		}
		overall := (float64(doneSec) + frac) / float64(stats.SectionsTotal)
		pct := int(overall * 100)
		if pct > 99 && doneSec < stats.SectionsTotal {
			pct = 99
		}
		if pct > stats.Percent {
			stats.Percent = pct
		}
		stats.Section = title
		stats.SectionsDone = doneSec
		observe(stats)
	}
	for secIdx, section := range workSections {
		deleted := batch[section.Key]
		allDeleted := batch[""]
		stats.Section = section.Title
		stats.SectionsDone = secIdx
		emitSectionFrac(secIdx, section.Title, 0)
		scanStarted := time.Now().Unix()
		const sectionSchema = "v2"
		marker := ""
		if section.Marker != "" {
			marker = sectionSchema + "/" + section.Marker
		} else if section.ContentChangedAt > 0 || section.ScannedAt > 0 {
			marker = fmt.Sprintf("%s/%d/%d/%d", sectionSchema, section.UpdatedAt, section.ScannedAt, section.ContentChangedAt)
		}
		forceFull := deleted || allDeleted
		if delta, ok := src.(media.ChangeSource); ok && !forceFull {
			checkpoint, fullAt, oldMarker, e := db.DeltaState(ctx, scope, srv.ClientIdentifier, section.Key)
			if e != nil {
				return stats, e
			}
			if checkpoint > 0 && fullAt > 0 && strings.HasPrefix(oldMarker, sectionSchema+"/") && time.Since(time.Unix(fullAt, 0)) < 24*time.Hour && checkpoint <= scanStarted {
				used, e := incremental(ctx, delta, src, db, scope, srv, section, oldMarker, marker, checkpoint, &stats, observe)
				if e != nil {
					return stats, e
				}
				if used {
					if e = db.FinishDelta(ctx, scope, srv.ClientIdentifier, section.Key, marker, scanStarted); e != nil {
						return stats, e
					}
					emitSectionFrac(secIdx+1, section.Title, 0)
					continue
				}
				forceFull = true
			}
		}
		current, e := db.SectionCurrent(ctx, scope, srv.ClientIdentifier, section.Key, marker, 24*time.Hour)
		if e != nil {
			return stats, e
		}
		if current && !forceFull {
			emitSectionFrac(secIdx+1, section.Title, 0)
			continue
		}
		queue := []task{{section.Type, section.Key, section.Key}}
		seen := map[task]bool{}
		for len(queue) > 0 {
			if err = ctx.Err(); err != nil {
				return stats, err
			}
			current := queue[0]
			queue = queue[1:]
			if seen[current] {
				continue
			}
			seen[current] = true
			l := store.List{Scope: scope, Server: srv.ClientIdentifier, Kind: current.kind, Key: current.key, Section: current.section}
			scan, e := db.Begin(ctx, l)
			if e != nil {
				return stats, e
			}
			base, span := 0.0, 1.0
			if section.Type == "show" && current.kind == "show" {
				base, span = 0.0, 0.20
			} else if section.Type == "show" {
				base, span = 0.20, 0.80
			}
			listObserve := func(frac float64) { emitSectionFrac(secIdx, section.Title, base+frac*span) }
			children, e := scanList(ctx, src, db, scan, srv, current, &stats, observe, listObserve)
			if e != nil {
				db.Abort(context.Background(), scan)
				return stats, e
			}
			if e = db.Finish(ctx, scan); e != nil {
				db.Abort(context.Background(), scan)
				return stats, e
			}
			stats.Lists++
			if observe != nil {
				observe(stats)
			}
			if bulk, ok := src.(media.BulkSource); ok && current.kind == "show" && len(children) > 0 {
				seasons, e := bulkLists(ctx, bulk, db, scope, srv, section.Key, "season", children, &stats, observe, func(f float64) { emitSectionFrac(secIdx, section.Title, 0.20+f*0.25) })
				if e == nil {
					_, e = bulkLists(ctx, bulk, db, scope, srv, section.Key, "episode", seasons, &stats, observe, func(f float64) { emitSectionFrac(secIdx, section.Title, 0.45+f*0.55) })
				}
				if e != nil {
					return stats, e
				}
				for _, t := range children {
					seen[t] = true
				}
				for _, t := range seasons {
					seen[t] = true
				}
				continue
			}
			queue = append(queue, children...)
		}
		keys := make([]store.ListKey, 0, len(seen))
		for t := range seen {
			keys = append(keys, store.ListKey{Kind: t.kind, Key: t.key})
		}
		if err = db.FinishSection(ctx, scope, srv.ClientIdentifier, section.Key, marker, keys, scanStarted); err != nil {
			return stats, err
		}
		emitSectionFrac(secIdx+1, section.Title, 0)
	}
	if !refreshing && stats.SectionsTotal > 0 {
		stats.SectionsDone = stats.SectionsTotal
		stats.Percent = 100
		if observe != nil {
			observe(stats)
		}
	}
	if refreshing {
		return stats, errors.New("library is refreshing")
	}
	return stats, nil
}

// A changed total or a premature last page must not replace a complete list.
type pageTracker struct{ total *int }

func (scan *pageTracker) check(page media.Page, start int) error {
	if page.Total != nil {
		if scan.total != nil && *scan.total != *page.Total {
			return errors.New("catalogue changed during scan")
		}
		scan.total = page.Total
	}
	end := start + len(page.Items)
	if page.Next != 0 && page.Next != end {
		return errors.New("unexpected catalogue offset")
	}
	if scan.total != nil && (end > *scan.total || (end == *scan.total) != (page.Next == 0)) {
		return errors.New("incomplete catalogue page")
	}
	return nil
}

func scanList(ctx context.Context, src Source, db *store.Store, scan *store.Scan, srv media.Server, t task, stats *Stats, observe func(Stats), onFrac func(float64)) ([]task, error) {
	q := media.Query{Kind: t.kind, Key: t.key, Size: media.PageSize}
	var children []task
	var tracker pageTracker
	itemSeen := map[string]bool{}
	scanned := 0
	for {
		page, err := src.Page(ctx, srv, q)
		if err != nil {
			return nil, err
		}
		if err = tracker.check(page, q.Start); err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			if itemSeen[item.RatingKey] {
				return nil, fmt.Errorf("repeated item in paged %s list", t.kind)
			}
			itemSeen[item.RatingKey] = true
			switch t.kind {
			case "show":
				children = append(children, task{"season", item.RatingKey, t.section})
			case "season":
				children = append(children, task{"episode", item.RatingKey, t.section})
			}
		}
		if err = db.Append(ctx, scan, page.Items); err != nil {
			return nil, err
		}
		scanned += len(page.Items)
		stats.Items += len(page.Items)
		if onFrac != nil && tracker.total != nil && *tracker.total > 0 {
			onFrac(float64(scanned) / float64(*tracker.total))
		} else if observe != nil {
			observe(*stats)
		}
		if page.Next == 0 {
			if onFrac != nil {
				onFrac(1.0)
			}
			return children, nil
		}
		if page.Next <= q.Start || page.Size < 1 || page.Size > media.PageSize {
			return nil, errors.New("server returned invalid pagination")
		}
		q.Start = page.Next
		q.Size = page.Size
	}
}

// bulkLists stages a whole section's children in paged batches. The server's
// type-specific listing avoids one HTTP request for every show and season.
func bulkLists(ctx context.Context, src media.BulkSource, db *store.Store, scope string, srv media.Server, section, kind string, parents []task, stats *Stats, observe func(Stats), onFrac func(float64)) ([]task, error) {
	scans := make(map[string]*store.Scan, len(parents))
	orderedKeys := make([]string, 0, len(parents))
	for _, parent := range parents {
		scan, err := db.Begin(ctx, store.List{Scope: scope, Server: srv.ClientIdentifier, Kind: kind, Key: parent.key, Section: section})
		if err != nil {
			return nil, err
		}
		scans[parent.key] = scan
		orderedKeys = append(orderedKeys, parent.key)
	}
	sort.Strings(orderedKeys)
	allScans := make([]*store.Scan, len(orderedKeys))
	for i, k := range orderedKeys {
		allScans[i] = scans[k]
	}
	success := false
	defer func() {
		if !success {
			_ = db.AbortBatch(context.Background(), allScans)
		}
	}()
	start, size := 0, media.PageSize
	seen := map[string]bool{}
	var children []task
	var tracker pageTracker
	count := 0
	for {
		page, err := src.BulkChildren(ctx, srv, section, kind, start, size)
		if err != nil {
			return nil, err
		}
		if err = tracker.check(page, start); err != nil {
			return nil, err
		}
		groups := map[string][]media.Item{}
		for _, item := range page.Items {
			if seen[item.RatingKey] || scans[item.ParentRatingKey] == nil {
				return nil, errors.New("inconsistent bulk list")
			}
			seen[item.RatingKey] = true
			groups[item.ParentRatingKey] = append(groups[item.ParentRatingKey], item)
			if kind == "season" {
				children = append(children, task{"episode", item.RatingKey, section})
			}
		}
		batches := make([]store.Batch, 0, len(groups))
		for parent, items := range groups {
			batches = append(batches, store.Batch{Scan: scans[parent], Items: items})
		}
		if err = db.AppendBatch(ctx, batches); err != nil {
			return nil, err
		}
		count += len(page.Items)
		if onFrac != nil && tracker.total != nil && *tracker.total > 0 {
			oldItems := stats.Items
			stats.Items = oldItems + count
			onFrac(float64(count) / float64(*tracker.total))
			stats.Items = oldItems
		} else if observe != nil {
			snapshot := *stats
			snapshot.Items += count
			observe(snapshot)
		}
		if page.Next == 0 {
			break
		}
		if page.Next <= start || page.Size < 1 || page.Size > media.PageSize {
			return nil, errors.New("invalid bulk paging")
		}
		start, size = page.Next, page.Size
	}
	if err := db.FinishBatch(ctx, allScans); err != nil {
		return nil, err
	}
	stats.Lists += len(scans)
	stats.Items += count
	if onFrac != nil {
		onFrac(1.0)
	} else if observe != nil {
		observe(*stats)
	}
	success = true
	return children, nil
}

// Incremental changes refresh only affected lists. A periodic full scan remains
// necessary because deleted Plex items do not appear in an updated-at query.
func incremental(ctx context.Context, delta media.ChangeSource, src Source, db *store.Store, scope string, srv media.Server, section media.Section, oldMarker, marker string, checkpoint int64, stats *Stats, observe func(Stats)) (bool, error) {
	kinds := []string{"movie"}
	if section.Type == "show" {
		kinds = []string{"show", "season", "episode"}
	}
	var changes []media.Change
	for _, kind := range kinds {
		rows, err := delta.Changes(ctx, srv, section.Key, kind, max(0, checkpoint-3600))
		if err != nil {
			return false, err
		}
		changes = append(changes, rows...)
		if len(changes) > media.ChangeLimit {
			return false, nil
		}
	}
	if len(changes) == 0 {
		return marker == oldMarker, nil
	}
	var tsKeys []string
	for _, c := range changes {
		if c.UpdatedAt > 0 {
			tsKeys = append(tsKeys, c.Key)
		}
	}
	if len(tsKeys) > 0 {
		storedTS, err := db.ItemUpdatedAt(ctx, scope, srv.ClientIdentifier, tsKeys)
		if err != nil {
			return false, err
		}
		filtered := changes[:0]
		for _, c := range changes {
			if stored, ok := storedTS[c.Key]; c.UpdatedAt > 0 && ok && stored >= c.UpdatedAt {
				continue
			}
			filtered = append(filtered, c)
		}
		changes = filtered
		if len(changes) == 0 {
			return marker == oldMarker, nil
		}
	}
	queue := []task{{section.Type, section.Key, section.Key}}
	for _, change := range changes {
		switch change.Kind {
		case "show":
			queue = append(queue, task{"season", change.Key, section.Key})
		case "season":
			if change.Parent == "" {
				return false, nil
			}
			queue = append(queue, task{"season", change.Parent, section.Key}, task{"episode", change.Key, section.Key})
		case "episode":
			if change.Parent == "" || change.Grandparent == "" {
				return false, nil
			}
			queue = append(queue, task{"season", change.Grandparent, section.Key}, task{"episode", change.Parent, section.Key})
		}
	}
	seen := map[task]bool{}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		current := queue[0]
		queue = queue[1:]
		if seen[current] {
			continue
		}
		seen[current] = true
		l := store.List{Scope: scope, Server: srv.ClientIdentifier, Kind: current.kind, Key: current.key, Section: section.Key}
		scan, err := db.Begin(ctx, l)
		if err != nil {
			return false, err
		}
		children, err := scanList(ctx, src, db, scan, srv, current, stats, observe, nil)
		if err != nil {
			db.Abort(context.Background(), scan)
			return false, err
		}
		if err = db.Finish(ctx, scan); err != nil {
			db.Abort(context.Background(), scan)
			return false, err
		}
		stats.Lists++
		if observe != nil {
			observe(*stats)
		}
		// New seasons have no complete cached episode list yet.
		if current.kind == "season" {
			for _, child := range children {
				l := store.List{Scope: scope, Server: srv.ClientIdentifier, Kind: child.kind, Key: child.key}
				_, e := db.Section(ctx, l)
				if errors.Is(e, store.ErrMissing) {
					queue = append(queue, child)
				} else if e != nil {
					return false, e
				}
			}
		}
	}
	return true, nil
}
