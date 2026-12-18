// Package store holds CineBridge's own media catalogue. It never touches Kodi's database.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
	"github.com/neverafraid1/cinebridge-kodi/internal/media"
	"github.com/neverafraid1/cinebridge-kodi/internal/progress"
)

type sqliteConnector struct {
	dsn string
	drv *sqlite3.SQLiteDriver
}

func (c sqliteConnector) Connect(context.Context) (driver.Conn, error) { return c.drv.Open(c.dsn) }
func (c sqliteConnector) Driver() driver.Driver                        { return c.drv }

// SystemMemoryBytes reads physical RAM from /proc/meminfo on Linux (0 if unavailable).
func SystemMemoryBytes() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			if kb, err := strconv.ParseInt(fields[1], 10, 64); err == nil && kb > 0 {
				return kb * 1024
			}
		}
		break
	}
	return 0
}

func adaptiveMmapBytes() int64 {
	if ^uint(0)>>63 != 1 {
		return 0
	}
	if SystemMemoryBytes() > 2<<30 {
		return 512 << 20
	}
	return 128 << 20
}

func openSQLite(dsn string, pragmas []string) *sql.DB {
	drv := &sqlite3.SQLiteDriver{
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			for _, q := range pragmas {
				if q == "" {
					continue
				}
				if _, err := conn.Exec(q, nil); err != nil {
					return err
				}
			}
			return nil
		},
	}
	return sql.OpenDB(sqliteConnector{dsn: dsn, drv: drv})
}

var ErrMissing = errors.New("catalogue list not synchronized")

type cachedSelection struct {
	sel        Selection
	configured bool
}

type cachedLibraries struct {
	name     string
	sections []media.Section
	missing  bool
}

type Store struct {
	db, read *sql.DB
	bfMu     sync.Mutex
	bfCancel context.CancelFunc
	bfWG     sync.WaitGroup
	metaMu   sync.RWMutex
	metaGen  uint64
	selCache map[string]cachedSelection
	libCache map[string]cachedLibraries

	scanWatchMu  sync.Mutex
	openScans    int
	touchedWatch map[string]struct{}

	yieldMu sync.RWMutex
	yieldFn func(context.Context) error
}

// SetBackgroundYield installs an optional hook that background batch writers
// call before acquiring the single SQLite write connection so active playback
// and foreground UI requests never queue behind maintenance transactions.
func (s *Store) SetBackgroundYield(fn func(context.Context) error) {
	s.yieldMu.Lock()
	s.yieldFn = fn
	s.yieldMu.Unlock()
}

// YieldBackground blocks while high-priority foreground or playback work owns
// priority, returning immediately if ctx is cancelled or no hook is set.
func (s *Store) YieldBackground(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.yieldMu.RLock()
	fn := s.yieldFn
	s.yieldMu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

func watchTouchKey(scope, server, key string) string {
	return scope + "\x00" + server + "\x00" + key
}

func (s *Store) registerScan(scan *Scan) {
	if scan == nil {
		return
	}
	s.scanWatchMu.Lock()
	if !scan.registered && !scan.done {
		scan.registered = true
		s.openScans++
	}
	s.scanWatchMu.Unlock()
}

func (s *Store) releaseScans(scans []*Scan) {
	s.scanWatchMu.Lock()
	for _, scan := range scans {
		if scan == nil || scan.done {
			continue
		}
		scan.done = true
		if scan.registered {
			scan.registered = false
			if s.openScans > 0 {
				s.openScans--
			}
		}
	}
	if s.openScans == 0 {
		s.touchedWatch = nil
	}
	s.scanWatchMu.Unlock()
}

func (s *Store) markWatchTouched(scope, server string, keys ...string) {
	s.scanWatchMu.Lock()
	if s.openScans > 0 {
		if s.touchedWatch == nil {
			s.touchedWatch = make(map[string]struct{}, len(keys))
		}
		for _, k := range keys {
			if k != "" {
				s.touchedWatch[watchTouchKey(scope, server, k)] = struct{}{}
			}
		}
	}
	s.scanWatchMu.Unlock()
}

func (s *Store) snapshotTouchedWatch() map[string]struct{} {
	s.scanWatchMu.Lock()
	defer s.scanWatchMu.Unlock()
	if len(s.touchedWatch) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(s.touchedWatch))
	for k := range s.touchedWatch {
		out[k] = struct{}{}
	}
	return out
}

func scopeServerKey(scope, server string) string { return scope + "\x00" + server }

func (s *Store) clearMetaCache() {
	s.metaMu.Lock()
	s.metaGen++
	s.selCache = nil
	s.libCache = nil
	s.metaMu.Unlock()
}

type List struct{ Scope, Server, Kind, Key, Section string }
type Scan struct {
	list       List
	generation string
	count      int
	staged     []stagedItem
	registered bool
	done       bool
}

type Progress struct {
	Stage   string
	Percent int
	Done    int
	Total   int
}
type ProgressFunc func(Progress)

func Open(dir string) (*Store, error) {
	return OpenWithProgress(dir, nil)
}

func OpenWithProgress(dir string, onProgress ProgressFunc) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "library.sqlite3")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		return nil, err
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uri := (&url.URL{Scheme: "file", Path: absolute}).String()
	mmapSQL := ""
	if mmapBytes := adaptiveMmapBytes(); mmapBytes > 0 {
		mmapSQL = fmt.Sprintf("PRAGMA mmap_size=%d", mmapBytes)
	}
	db := openSQLite(uri+"?mode=rwc&_txlock=immediate", []string{
		"PRAGMA busy_timeout=15000",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA temp_store=MEMORY",
		"PRAGMA cache_size=-16000",
		"PRAGMA secure_delete=FAST",
		"PRAGMA journal_size_limit=16777216",
		mmapSQL,
	})
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	if onProgress != nil {
		onProgress(Progress{Stage: "schema", Percent: 5})
	}
	var hasItemMetaTbl, hasNewCols int
	if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='item_meta'`).Scan(&hasItemMetaTbl); err != nil {
		db.Close()
		return nil, err
	}
	if hasItemMetaTbl > 0 {
		if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('item_meta') WHERE name IN ('title','art','progress','pinyin_low')`).Scan(&hasNewCols); err != nil {
			db.Close()
			return nil, err
		}
		if hasNewCols < 4 {
			if _, err = db.ExecContext(ctx, `DROP INDEX IF EXISTS item_meta_search; DROP INDEX IF EXISTS item_meta_search_v2; DROP TABLE item_meta`); err != nil {
				db.Close()
				return nil, err
			}
		}
	}
	schema := `PRAGMA journal_mode=WAL;
 PRAGMA synchronous=NORMAL;
 PRAGMA temp_store=MEMORY;
 PRAGMA cache_size=-16000;
 PRAGMA journal_size_limit=16777216;
 DROP TABLE IF EXISTS pending_scans;
 DROP INDEX IF EXISTS lists_section;
 DROP INDEX IF EXISTS items_rating;
 DROP INDEX IF EXISTS credit_names_low;
 DROP INDEX IF EXISTS item_meta_hub;
 DROP INDEX IF EXISTS item_meta_sort_rating;
 DROP INDEX IF EXISTS item_meta_search;
 CREATE TABLE IF NOT EXISTS lists (scope TEXT NOT NULL, server TEXT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL, generation TEXT NOT NULL, count INTEGER NOT NULL, updated INTEGER NOT NULL, section TEXT NOT NULL, PRIMARY KEY(scope,server,kind,key));
 CREATE INDEX IF NOT EXISTS lists_section_v2 ON lists(scope,server,section,kind);
 CREATE TABLE IF NOT EXISTS pending_scan_lists (generation TEXT NOT NULL, scope TEXT NOT NULL, server TEXT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL, PRIMARY KEY(generation,scope,server,kind,key)) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS items (scope TEXT NOT NULL, server TEXT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL, generation TEXT NOT NULL, position INTEGER NOT NULL, rating_key TEXT NOT NULL, data BLOB NOT NULL, PRIMARY KEY(scope,server,kind,key,generation,position));
 CREATE INDEX IF NOT EXISTS items_rating_cov ON items(scope,server,rating_key,kind,key,generation);
 CREATE TABLE IF NOT EXISTS catalogue(scope TEXT NOT NULL, server TEXT NOT NULL, name TEXT NOT NULL, sections BLOB NOT NULL, PRIMARY KEY(scope,server));
 CREATE TABLE IF NOT EXISTS sync_preferences(scope TEXT NOT NULL,server TEXT NOT NULL,selection TEXT NOT NULL,PRIMARY KEY(scope,server));
 CREATE TABLE IF NOT EXISTS sync_sections (scope TEXT NOT NULL, server TEXT NOT NULL, section TEXT NOT NULL, marker TEXT NOT NULL, completed INTEGER NOT NULL, PRIMARY KEY(scope,server,section));
 CREATE TABLE IF NOT EXISTS sync_delta (scope TEXT NOT NULL, server TEXT NOT NULL, section TEXT NOT NULL, marker TEXT NOT NULL, checkpoint INTEGER NOT NULL, PRIMARY KEY(scope,server,section));
 INSERT OR IGNORE INTO sync_delta(scope,server,section,marker,checkpoint) SELECT scope,server,section,marker,completed FROM sync_sections;
 CREATE TABLE IF NOT EXISTS credit_items(scope TEXT, server TEXT, rating_key TEXT, updated INTEGER, work TEXT, digest BLOB, details BLOB NOT NULL, PRIMARY KEY(scope,server,rating_key)) WITHOUT ROWID;
 CREATE INDEX IF NOT EXISTS credits_by_cast ON credit_items(scope,server,digest,work);
 CREATE TABLE IF NOT EXISTS credit_sets(scope TEXT, server TEXT, digest BLOB, data BLOB NOT NULL, PRIMARY KEY(scope,server,digest)) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS credit_people(scope TEXT, server TEXT, person TEXT, digest BLOB, PRIMARY KEY(scope,server,person,digest)) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS credit_names(id_seq INTEGER PRIMARY KEY, scope TEXT NOT NULL, server TEXT NOT NULL, person TEXT NOT NULL, tag TEXT NOT NULL, tag_low TEXT NOT NULL, pid INTEGER NOT NULL DEFAULT 0, tag_key TEXT NOT NULL DEFAULT '', thumb TEXT NOT NULL DEFAULT '', UNIQUE(scope,server,person));
 CREATE VIRTUAL TABLE IF NOT EXISTS credit_names_fts USING fts5(tag_low, content='credit_names', content_rowid='id_seq', tokenize='trigram');
 CREATE VIRTUAL TABLE IF NOT EXISTS credit_names_short_fts USING fts5(grams, content='', contentless_delete=1, detail='none', tokenize='unicode61');
 CREATE TRIGGER IF NOT EXISTS credit_names_ai AFTER INSERT ON credit_names BEGIN INSERT INTO credit_names_fts(rowid, tag_low) VALUES (new.id_seq, new.tag_low); END;
 CREATE TRIGGER IF NOT EXISTS credit_names_ad AFTER DELETE ON credit_names BEGIN INSERT INTO credit_names_fts(credit_names_fts, rowid, tag_low) VALUES ('delete', old.id_seq, old.tag_low); END;
 CREATE TRIGGER IF NOT EXISTS credit_names_au AFTER UPDATE OF tag_low ON credit_names BEGIN INSERT INTO credit_names_fts(credit_names_fts, rowid, tag_low) VALUES ('delete', old.id_seq, old.tag_low); INSERT INTO credit_names_fts(rowid, tag_low) VALUES (new.id_seq, new.tag_low); END;
 CREATE TABLE IF NOT EXISTS item_tags(scope TEXT NOT NULL, server TEXT NOT NULL, kind TEXT NOT NULL, section TEXT NOT NULL, tag_type TEXT NOT NULL, tag TEXT NOT NULL, rating_key TEXT NOT NULL, year INTEGER NOT NULL DEFAULT 0, rating REAL NOT NULL DEFAULT 0, position INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(scope,server,kind,section,tag_type,tag,rating_key)) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS item_meta(scope TEXT NOT NULL, server TEXT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL, section TEXT NOT NULL, position INTEGER NOT NULL, rating_key TEXT NOT NULL, title TEXT NOT NULL DEFAULT '', title_sort TEXT NOT NULL DEFAULT '', title_low TEXT NOT NULL DEFAULT '', orig_title_low TEXT NOT NULL DEFAULT '', pinyin_low TEXT NOT NULL DEFAULT '', initial TEXT NOT NULL DEFAULT '', thumb TEXT NOT NULL DEFAULT '', art TEXT NOT NULL DEFAULT '', clear_logo TEXT NOT NULL DEFAULT '', year INTEGER NOT NULL DEFAULT 0, rating REAL NOT NULL DEFAULT 0, added_at INTEGER NOT NULL DEFAULT 0, watched INTEGER NOT NULL DEFAULT 0, in_progress INTEGER NOT NULL DEFAULT 0, progress INTEGER NOT NULL DEFAULT 0, is_uhd INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(scope,server,kind,key,position)) WITHOUT ROWID;
 CREATE INDEX IF NOT EXISTS item_meta_rating ON item_meta(scope,server,rating_key,section,year);
 CREATE INDEX IF NOT EXISTS item_meta_title ON item_meta(scope,server,kind,key,title_sort COLLATE NOCASE,position,watched,in_progress,is_uhd,initial);
 CREATE INDEX IF NOT EXISTS item_meta_sort_rating_v2 ON item_meta(scope,server,kind,key,rating DESC,position,watched,in_progress,is_uhd,rating_key);
 CREATE INDEX IF NOT EXISTS item_meta_sort_year ON item_meta(scope,server,kind,key,year DESC,position,watched,in_progress,is_uhd);
 CREATE INDEX IF NOT EXISTS item_meta_sort_recent ON item_meta(scope,server,kind,key,added_at DESC,position,watched,in_progress,is_uhd);
 CREATE INDEX IF NOT EXISTS item_meta_search_v2 ON item_meta(scope,server,kind,section,title_low,orig_title_low,pinyin_low,rating_key,year);
 CREATE TABLE IF NOT EXISTS meta_state (key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS outbox (id TEXT PRIMARY KEY, scope TEXT NOT NULL, server TEXT NOT NULL, key TEXT NOT NULL, state TEXT NOT NULL, seq INTEGER NOT NULL, offset INTEGER NOT NULL, duration INTEGER NOT NULL, base_offset INTEGER NOT NULL, base_count INTEGER NOT NULL, base_last INTEGER NOT NULL, conflict INTEGER NOT NULL DEFAULT 0, attempted INTEGER NOT NULL DEFAULT 0);`
	if _, err = db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, err
	}
	var hasAttemptedCol int
	if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('outbox') WHERE name='attempted'`).Scan(&hasAttemptedCol); err != nil {
		db.Close()
		return nil, err
	}
	if hasAttemptedCol == 0 {
		if _, err = db.ExecContext(ctx, `ALTER TABLE outbox ADD COLUMN attempted INTEGER NOT NULL DEFAULT 0`); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err = clearUncommittedDB(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	if err = backfillItemIndexes(ctx, db, onProgress); err != nil {
		db.Close()
		return nil, err
	}
	_, _ = db.ExecContext(ctx, `PRAGMA optimize=0x10002`)
	// One writer, bounded read-only snapshots. No reader queues behind a
	// long catalogue import, even during list replacement.
	read := openSQLite(uri+"?mode=ro", []string{
		"PRAGMA query_only=ON",
		"PRAGMA busy_timeout=15000",
		"PRAGMA temp_store=MEMORY",
		"PRAGMA cache_size=-4000",
		mmapSQL,
	})
	read.SetMaxOpenConns(4)
	pingCtx, pingCancel := context.WithTimeout(ctx, 15*time.Second)
	defer pingCancel()
	if err = read.PingContext(pingCtx); err != nil {
		read.Close()
		db.Close()
		return nil, err
	}
	return &Store{db: db, read: read}, nil
}

// StartBackgroundBackfill asynchronously populates credit_names and its FTS5
// indexes for upgraded databases without blocking service startup.
func (s *Store) StartBackgroundBackfill(ctx context.Context) {
	s.stopBackfill()
	bctx, cancel := context.WithCancel(ctx)
	s.bfMu.Lock()
	s.bfCancel = cancel
	s.bfWG.Add(1)
	s.bfMu.Unlock()
	go func() {
		defer s.bfWG.Done()
		_ = s.BackfillCreditNames(bctx)
	}()
}

func (s *Store) stopBackfill() {
	s.bfMu.Lock()
	cancel := s.bfCancel
	s.bfCancel = nil
	s.bfMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.bfWG.Wait()
}

func (s *Store) Close() error {
	s.stopBackfill()
	_, _ = s.db.Exec(`PRAGMA optimize`)
	return errors.Join(s.read.Close(), s.db.Close())
}
func valid(l List) bool {
	return l.Scope != "" && l.Server != "" && (media.Query{Kind: l.Kind, Key: l.Key, Size: 1}).Valid()
}
func (s *Store) Begin(ctx context.Context, l List) (*Scan, error) {
	if !valid(l) {
		return nil, errors.New("invalid list")
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	return &Scan{list: l, generation: hex.EncodeToString(b[:])}, nil
}

type Batch struct {
	Scan  *Scan
	Items []media.Item
}

func (s *Store) Append(ctx context.Context, scan *Scan, items []media.Item) error {
	return s.AppendBatch(ctx, []Batch{{Scan: scan, Items: items}})
}

// AppendBatch stages groups in a single transaction, retaining their separate order.
func (s *Store) AppendBatch(ctx context.Context, batches []Batch) error {
	if err := s.YieldBackground(ctx); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO items(scope,server,kind,key,generation,position,rating_key,data) VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	mark, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO pending_scan_lists(generation,scope,server,kind,key) VALUES(?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer mark.Close()
	for _, batch := range batches {
		scan := batch.Scan
		if scan == nil || !valid(scan.list) {
			return errors.New("invalid scan")
		}
		l := scan.list
		if _, e := mark.ExecContext(ctx, scan.generation, l.Scope, l.Server, l.Kind, l.Key); e != nil {
			return e
		}
		for i, item := range batch.Items {
			data, e := json.Marshal(item)
			if e != nil {
				return e
			}
			if _, e = stmt.ExecContext(ctx, l.Scope, l.Server, l.Kind, l.Key, scan.generation, scan.count+i, item.RatingKey, data); e != nil {
				return e
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for _, batch := range batches {
		scan := batch.Scan
		if scan.list.Kind == "movie" || scan.list.Kind == "show" {
			s.registerScan(scan)
			if scan.staged == nil {
				scan.staged = make([]stagedItem, 0, len(batch.Items))
			}
			for i := range batch.Items {
				scan.staged = append(scan.staged, stageFromMediaItem(scan.list.Kind, scan.count+i, &batch.Items[i]))
			}
		}
		scan.count += len(batch.Items)
	}
	return nil
}

func (s *Store) Finish(ctx context.Context, scan *Scan) error {
	return s.FinishBatch(ctx, []*Scan{scan})
}

// FinishBatch commits multiple staged lists in chunked transactions instead of
// issuing one fsync per show or season during bulk sync.
func (s *Store) FinishBatch(ctx context.Context, scans []*Scan) error {
	if len(scans) == 0 {
		return nil
	}
	const chunk = 50
	now := time.Now().Unix()
	for i := 0; i < len(scans); i += chunk {
		if err := s.YieldBackground(ctx); err != nil {
			return err
		}
		part := scans[i:min(i+chunk, len(scans))]
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		upsert, err := tx.PrepareContext(ctx, `INSERT INTO lists VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(scope,server,kind,key) DO UPDATE SET generation=excluded.generation,count=excluded.count,updated=excluded.updated,section=excluded.section`)
		if err != nil {
			tx.Rollback()
			return err
		}
		clean, err := tx.PrepareContext(ctx, `DELETE FROM items WHERE scope=? AND server=? AND kind=? AND key=? AND generation<>?`)
		if err != nil {
			upsert.Close()
			tx.Rollback()
			return err
		}
		unmark, err := tx.PrepareContext(ctx, `DELETE FROM pending_scan_lists WHERE generation=?`)
		if err != nil {
			clean.Close()
			upsert.Close()
			tx.Rollback()
			return err
		}
		for _, scan := range part {
			if scan == nil || !valid(scan.list) {
				unmark.Close()
				clean.Close()
				upsert.Close()
				tx.Rollback()
				return errors.New("invalid scan")
			}
			l := scan.list
			if l.Kind == "movie" || l.Kind == "show" {
				l.Section = effectiveSection(l)
			}
			if _, err = upsert.ExecContext(ctx, l.Scope, l.Server, l.Kind, l.Key, scan.generation, scan.count, now, l.Section); err != nil {
				unmark.Close()
				clean.Close()
				upsert.Close()
				tx.Rollback()
				return err
			}
			if _, err = clean.ExecContext(ctx, l.Scope, l.Server, l.Kind, l.Key, scan.generation); err != nil {
				unmark.Close()
				clean.Close()
				upsert.Close()
				tx.Rollback()
				return err
			}
			if _, err = unmark.ExecContext(ctx, scan.generation); err != nil {
				unmark.Close()
				clean.Close()
				upsert.Close()
				tx.Rollback()
				return err
			}
			if l.Kind == "movie" || l.Kind == "show" {
				staged := scan.staged
				if staged == nil {
					staged = []stagedItem{}
				}
				if touched := s.snapshotTouchedWatch(); len(touched) > 0 {
					for idx := range staged {
						if _, ok := touched[watchTouchKey(l.Scope, l.Server, staged[idx].ratingKey)]; !ok {
							continue
						}
						var raw []byte
						if qErr := tx.QueryRowContext(ctx, `SELECT data FROM items WHERE scope=? AND server=? AND kind=? AND key=? AND generation=? AND position=?`,
							l.Scope, l.Server, l.Kind, l.Key, scan.generation, staged[idx].pos).Scan(&raw); qErr == nil {
							var fresh media.Item
							if json.Unmarshal(raw, &fresh) == nil {
								upd := stageFromMediaItem(l.Kind, staged[idx].pos, &fresh)
								staged[idx].watched = upd.watched
								staged[idx].inProgress = upd.inProgress
								staged[idx].progress = upd.progress
							}
						}
					}
				}
				if err = indexListTx(ctx, tx, l, scan.generation, staged); err != nil {
					unmark.Close()
					clean.Close()
					upsert.Close()
					tx.Rollback()
					return err
				}
				scan.staged = nil
			}
		}
		unmark.Close()
		clean.Close()
		upsert.Close()
		if err = tx.Commit(); err != nil {
			return err
		}
		s.releaseScans(part)
	}
	return nil
}
func (s *Store) Abort(ctx context.Context, scan *Scan) error {
	if scan == nil {
		return nil
	}
	return s.AbortBatch(ctx, []*Scan{scan})
}

func (s *Store) AbortBatch(ctx context.Context, scans []*Scan) error {
	if len(scans) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	delItems, err := tx.PrepareContext(ctx, `DELETE FROM items WHERE scope=? AND server=? AND kind=? AND key=? AND generation=?
 AND NOT EXISTS (SELECT 1 FROM lists l WHERE l.scope=items.scope AND l.server=items.server AND l.kind=items.kind AND l.key=items.key AND l.generation=items.generation)`)
	if err != nil {
		return err
	}
	defer delItems.Close()
	delPending, err := tx.PrepareContext(ctx, `DELETE FROM pending_scan_lists WHERE generation=?`)
	if err != nil {
		return err
	}
	defer delPending.Close()
	for _, scan := range scans {
		if scan == nil {
			continue
		}
		l := scan.list
		if _, err = delItems.ExecContext(ctx, l.Scope, l.Server, l.Kind, l.Key, scan.generation); err != nil {
			return err
		}
		if _, err = delPending.ExecContext(ctx, scan.generation); err != nil {
			return err
		}
		scan.staged = nil
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.releaseScans(scans)
	return nil
}
func (s *Store) Page(ctx context.Context, l List, start, size int) (media.Page, error) {
	return s.page(ctx, l, start, size, "")
}

func (s *Store) page(ctx context.Context, l List, start, size int, focus string) (media.Page, error) {
	if !valid(l) || start < 0 || size < 1 || size > media.PageSize {
		return media.Page{}, errors.New("invalid page")
	}
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return media.Page{}, err
	}
	defer tx.Rollback()
	var gen string
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT generation,count FROM lists WHERE scope=? AND server=? AND kind=? AND key=?`, l.Scope, l.Server, l.Kind, l.Key).Scan(&gen, &count); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return media.Page{}, ErrMissing
		}
		return media.Page{}, err
	}
	// Resolve the target and read the surrounding page in the same snapshot.
	if focus != "" && count > 0 && (l.Kind == "episode" || l.Kind == "season") {
		var position int
		err = tx.QueryRowContext(ctx, `SELECT position,rating_key FROM items
        WHERE scope=? AND server=? AND kind=? AND key=? AND generation=?
        ORDER BY CASE
          WHEN rating_key=? THEN 0
          WHEN kind='season' AND json_extract(data,'$.index')=0 THEN 5
          WHEN json_extract(data,'$.viewOffset')>0 THEN 1
          WHEN kind='season' AND json_extract(data,'$.viewedLeafCount') BETWEEN 1 AND json_extract(data,'$.leafCount')-1 THEN 2
          WHEN kind='season' AND COALESCE(json_extract(data,'$.viewedLeafCount'),0)<COALESCE(json_extract(data,'$.leafCount'),1) THEN 3
          WHEN kind='episode' AND COALESCE(json_extract(data,'$.viewCount'),0)=0 THEN 3
          ELSE 4 END,
          CASE WHEN json_extract(data,'$.viewOffset')>0 THEN json_extract(data,'$.lastViewedAt') END DESC,
          position LIMIT 1`, l.Scope, l.Server, l.Kind, l.Key, gen, focus).Scan(&position, &focus)
		if err != nil {
			return media.Page{}, err
		}
		start = max(0, min(count-size, position-size/2))
	}
	rows, err := tx.QueryContext(ctx, `SELECT data FROM items WHERE scope=? AND server=? AND kind=? AND key=? AND generation=? AND position>=? ORDER BY position LIMIT ?`, l.Scope, l.Server, l.Kind, l.Key, gen, start, size)
	if err != nil {
		return media.Page{}, err
	}
	defer rows.Close()
	p := media.Page{Items: []media.Item{}, Start: start, Size: size, Total: &count, FocusKey: focus}
	for rows.Next() {
		var raw []byte
		var item media.Item
		if err = rows.Scan(&raw); err != nil {
			return p, err
		}
		if err = json.Unmarshal(raw, &item); err != nil {
			return p, fmt.Errorf("catalogue item: %w", err)
		}
		p.Items = append(p.Items, item)
	}
	if err = rows.Err(); err != nil {
		return p, err
	}
	if start+len(p.Items) < count && len(p.Items) > 0 {
		p.Next = start + len(p.Items)
	}
	return p, nil
}
func (s *Store) ClearScope(ctx context.Context, scope string) error {
	s.stopBackfill()
	s.clearMetaCache()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM credit_names_short_fts WHERE rowid IN (SELECT id_seq FROM credit_names WHERE scope=?)`, scope); err != nil {
		return err
	}
	for _, table := range []string{"credit_names", "credit_people", "credit_items", "credit_sets", "item_meta", "item_tags", "pending_scan_lists", "items", "lists", "catalogue", "outbox", "sync_preferences", "sync_sections", "sync_delta"} {
		if _, err = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE scope=?", scope); err != nil {
			return err
		}
	}
	var anyLeft int
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credit_names LIMIT 1)`).Scan(&anyLeft); err != nil {
		return err
	}
	if anyLeft == 0 {
		if _, err = tx.ExecContext(ctx, `DELETE FROM meta_state WHERE key IN ('credit_names_backfilled','credit_names_pinyin_v1','short_fts_cursor','short_fts_target')`); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.clearMetaCache()
	return nil
}
func (s *Store) Section(ctx context.Context, l List) (string, error) {
	var section string
	err := s.read.QueryRowContext(ctx, `SELECT section FROM lists WHERE scope=? AND server=? AND kind=? AND key=?`, l.Scope, l.Server, l.Kind, l.Key).Scan(&section)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrMissing
	}
	return section, err
}

// Queue preserves the original remote baseline across retries within a session,
// handles same-sequence retries idempotently, and supersedes any older outbox
// records on the same item once a new playback session emits progress.
func (s *Store) Queue(ctx context.Context, r progress.Record) (progress.Record, error) {
	return s.QueueAndUpdateWatchState(ctx, r, false, 0)
}

func queueTx(ctx context.Context, tx *sql.Tx, r progress.Record) (progress.Record, error) {
	if r.ID == "" || r.Scope == "" || r.Server == "" || r.Key == "" || r.Duration <= 0 || r.Offset < 0 || r.Offset > r.Duration || r.Seq < 1 {
		return progress.Record{}, errors.New("invalid progress")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM outbox WHERE scope=? AND server=? AND key=? AND id<>?`,
		r.Scope, r.Server, r.Key, r.ID); err != nil {
		return progress.Record{}, err
	}
	var conflict, attempted int
	if err := tx.QueryRowContext(ctx, `INSERT INTO outbox(id,scope,server,key,state,seq,offset,duration,base_offset,base_count,base_last,conflict,attempted) VALUES(?,?,?,?,?,?,?,?,?,?,?,0,0)
 ON CONFLICT(id) DO UPDATE SET
  state=excluded.state,
  seq=excluded.seq,
  offset=excluded.offset,
  duration=excluded.duration,
  attempted=CASE WHEN excluded.seq>outbox.seq THEN 0 ELSE outbox.attempted END
 WHERE excluded.seq>=outbox.seq AND excluded.scope=outbox.scope AND excluded.server=outbox.server AND excluded.key=outbox.key
 RETURNING base_offset,base_count,base_last,conflict,attempted`,
		r.ID, r.Scope, r.Server, r.Key, r.State, r.Seq, r.Offset, r.Duration, r.Base.Offset, r.Base.Count, r.Base.LastViewed).Scan(&r.Base.Offset, &r.Base.Count, &r.Base.LastViewed, &conflict, &attempted); err != nil {
		return progress.Record{}, err
	}
	r.Conflict = conflict != 0
	r.Attempted = attempted != 0
	return r, nil
}

// QueueAndUpdateWatchState atomically persists the playback event in outbox and,
// when updateCatalog is true, updates cached catalogue items and item_meta in
// the exact same SQLite transaction so half-committed states cannot occur.
func (s *Store) QueueAndUpdateWatchState(ctx context.Context, r progress.Record, updateCatalog bool, nowUnix int64) (progress.Record, error) {
	if r.ID == "" || r.Scope == "" || r.Server == "" || r.Key == "" || r.Duration <= 0 || r.Offset < 0 || r.Offset > r.Duration || r.Seq < 1 {
		return progress.Record{}, errors.New("invalid progress")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return progress.Record{}, err
	}
	defer tx.Rollback()
	pending, err := queueTx(ctx, tx, r)
	if err != nil {
		return progress.Record{}, err
	}
	var touched []string
	if updateCatalog {
		snap := progress.LocalSnapshot(pending, nowUnix)
		touched, err = s.updateWatchStateTx(ctx, tx, r.Scope, r.Server, r.Key, snap)
		if err != nil {
			return progress.Record{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return progress.Record{}, err
	}
	if len(touched) > 0 {
		s.markWatchTouched(r.Scope, r.Server, touched...)
	}
	return pending, nil
}
func (s *Store) Pending(ctx context.Context, id string) (progress.Record, error) {
	var r progress.Record
	var conflict, attempted int
	err := s.db.QueryRowContext(ctx, `SELECT id,scope,server,key,state,seq,offset,duration,base_offset,base_count,base_last,conflict,attempted FROM outbox WHERE id=?`, id).Scan(&r.ID, &r.Scope, &r.Server, &r.Key, &r.State, &r.Seq, &r.Offset, &r.Duration, &r.Base.Offset, &r.Base.Count, &r.Base.LastViewed, &conflict, &attempted)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrMissing
	}
	r.Conflict = conflict != 0
	r.Attempted = attempted != 0
	return r, err
}
func (s *Store) PendingForKey(ctx context.Context, scope, server, key string) (progress.Record, error) {
	var r progress.Record
	var conflict, attempted int
	err := s.read.QueryRowContext(ctx, `SELECT id,scope,server,key,state,seq,offset,duration,base_offset,base_count,base_last,conflict,attempted FROM outbox WHERE scope=? AND server=? AND key=? ORDER BY rowid DESC LIMIT 1`, scope, server, key).Scan(
		&r.ID, &r.Scope, &r.Server, &r.Key, &r.State, &r.Seq, &r.Offset, &r.Duration, &r.Base.Offset, &r.Base.Count, &r.Base.LastViewed, &conflict, &attempted)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrMissing
	}
	r.Conflict = conflict != 0
	r.Attempted = attempted != 0
	return r, err
}
func (s *Store) MarkAttempted(ctx context.Context, id string, seq int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE outbox SET attempted=1 WHERE id=? AND seq=?`, id, seq)
	return err
}
func (s *Store) Ack(ctx context.Context, id string, seq int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM outbox WHERE id<>? AND EXISTS (SELECT 1 FROM outbox cur WHERE cur.id=? AND cur.seq=? AND cur.scope=outbox.scope AND cur.server=outbox.server AND cur.key=outbox.key)`, id, id, seq); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM outbox WHERE id=? AND seq=?`, id, seq); err != nil {
		return err
	}
	return tx.Commit()
}

// AckOrAdvanceBase removes the outbox record if its sequence still matches seq
// (also pruning any older session rows on the same item); if a newer event for
// the same session arrived while seq was in flight, it advances outbox.base_*
// to nextBase so the newer event won't falsely conflict against the remote
// update just committed.
func (s *Store) AckOrAdvanceBase(ctx context.Context, id string, seq int64, nextBase progress.Snapshot) (bool, error) {
	return s.AckOrAdvanceWatchState(ctx, id, seq, nextBase, "", "", "", false)
}

// AckOrAdvanceWatchState atomically ACKs/advances the outbox row and (when the
// row is ACKed and updateCatalog is true) applies nextBase to local catalogue
// items in the same transaction.
func (s *Store) AckOrAdvanceWatchState(ctx context.Context, id string, seq int64, nextBase progress.Snapshot, scope, server, key string, updateCatalog bool) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM outbox WHERE id<>? AND EXISTS (SELECT 1 FROM outbox cur WHERE cur.id=? AND cur.scope=outbox.scope AND cur.server=outbox.server AND cur.key=outbox.key)`, id, id); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM outbox WHERE id=? AND seq=?`, id, seq)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		var touched []string
		if updateCatalog && scope != "" && server != "" && key != "" {
			touched, err = s.updateWatchStateTx(ctx, tx, scope, server, key, nextBase)
			if err != nil {
				return false, err
			}
		}
		if err = tx.Commit(); err != nil {
			return false, err
		}
		if len(touched) > 0 {
			s.markWatchTouched(scope, server, touched...)
		}
		return true, nil
	}
	if _, err = tx.ExecContext(ctx, `UPDATE outbox SET base_offset=?,base_count=?,base_last=? WHERE id=? AND seq>?`,
		nextBase.Offset, nextBase.Count, nextBase.LastViewed, id, seq); err != nil {
		return false, err
	}
	return false, tx.Commit()
}
func (s *Store) Conflict(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE outbox SET conflict=1 WHERE id=?`, id)
	return err
}

// SectionCurrent checks a server-provided change marker with a bounded reconciliation interval.
func (s *Store) SectionCurrent(ctx context.Context, scope, server, section, marker string, maxAge time.Duration) (bool, error) {
	var saved string
	var completed int64
	err := s.read.QueryRowContext(ctx, `SELECT marker,completed FROM sync_sections WHERE scope=? AND server=? AND section=?`, scope, server, section).Scan(&saved, &completed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return marker != "" && marker == saved && time.Since(time.Unix(completed, 0)) < maxAge, nil
}

type ListKey struct{ Kind, Key string }

// FinishSection records a complete pass and removes only lists absent from that pass.
func (s *Store) FinishSection(ctx context.Context, scope, server, section, marker string, keys []ListKey, checkpoint int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS current_scan(kind TEXT NOT NULL,key TEXT NOT NULL,PRIMARY KEY(kind,key))`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM current_scan`); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO current_scan(kind,key) VALUES(?,?)`)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if _, err = stmt.ExecContext(ctx, key.Kind, key.Key); err != nil {
			stmt.Close()
			return err
		}
	}
	stmt.Close()
	rows, err := tx.QueryContext(ctx, `SELECT kind, key FROM lists WHERE scope=? AND server=? AND section=? AND NOT EXISTS (SELECT 1 FROM current_scan WHERE current_scan.kind=lists.kind AND current_scan.key=lists.key)`, scope, server, section)
	if err != nil {
		return err
	}
	var stale []ListKey
	for rows.Next() {
		var lk ListKey
		if err = rows.Scan(&lk.Kind, &lk.Key); err != nil {
			rows.Close()
			return err
		}
		stale = append(stale, lk)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if len(stale) > 0 {
		delItems, err := tx.PrepareContext(ctx, `DELETE FROM items WHERE scope=? AND server=? AND kind=? AND key=?`)
		if err != nil {
			return err
		}
		for _, lk := range stale {
			if _, err = delItems.ExecContext(ctx, scope, server, lk.Kind, lk.Key); err != nil {
				delItems.Close()
				return err
			}
			if lk.Kind == "movie" || lk.Kind == "show" {
				if _, err = tx.ExecContext(ctx, `DELETE FROM item_meta WHERE scope=? AND server=? AND kind=? AND key=?`, scope, server, lk.Kind, lk.Key); err != nil {
					delItems.Close()
					return err
				}
				if _, err = tx.ExecContext(ctx, `DELETE FROM item_tags WHERE scope=? AND server=? AND kind=? AND section=? AND NOT EXISTS (SELECT 1 FROM current_scan cs WHERE cs.kind=?)`, scope, server, lk.Kind, section, lk.Kind); err != nil {
					delItems.Close()
					return err
				}
			}
		}
		delItems.Close()
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM lists WHERE scope=? AND server=? AND section=? AND NOT EXISTS (SELECT 1 FROM current_scan WHERE current_scan.kind=lists.kind AND current_scan.key=lists.key)`, scope, server, section); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO sync_sections VALUES(?,?,?,?,?) ON CONFLICT(scope,server,section) DO UPDATE SET marker=excluded.marker,completed=excluded.completed`, scope, server, section, marker, time.Now().Unix()); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO sync_delta VALUES(?,?,?,?,?) ON CONFLICT(scope,server,section) DO UPDATE SET marker=excluded.marker,checkpoint=excluded.checkpoint`, scope, server, section, marker, checkpoint); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) PendingForScope(ctx context.Context, scope, server string) ([]progress.Record, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT id,scope,server,key,state,seq,offset,duration,base_offset,base_count,base_last,conflict,attempted FROM outbox WHERE scope=? AND server=? ORDER BY rowid`, scope, server)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []progress.Record{}
	for rows.Next() {
		var r progress.Record
		var conflict, attempted int
		if err = rows.Scan(&r.ID, &r.Scope, &r.Server, &r.Key, &r.State, &r.Seq, &r.Offset, &r.Duration, &r.Base.Offset, &r.Base.Count, &r.Base.LastViewed, &conflict, &attempted); err != nil {
			return nil, err
		}
		r.Conflict = conflict != 0
		r.Attempted = attempted != 0
		records = append(records, r)
	}
	return records, rows.Err()
}

// ItemUpdatedAt returns the highest active stored updatedAt timestamp for each
// requested ratingKey so overlap-window incremental polls can skip changes that
// are already reflected in local SQLite.
func (s *Store) ItemUpdatedAt(ctx context.Context, scope, server string, keys []string) (map[string]int64, error) {
	out := make(map[string]int64, len(keys))
	if len(keys) == 0 || scope == "" || server == "" {
		return out, nil
	}
	const batchSize = 200
	for i := 0; i < len(keys); i += batchSize {
		chunk := keys[i:min(i+batchSize, len(keys))]
		placeholders := strings.TrimRight(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, 0, 2+len(chunk))
		args = append(args, scope, server)
		for _, k := range chunk {
			args = append(args, k)
		}
		q := `SELECT i.rating_key, COALESCE(MAX(CAST(json_extract(i.data,'$.updatedAt') AS INTEGER)), 0)
 FROM items i
 JOIN lists l ON l.scope=i.scope AND l.server=i.server AND l.kind=i.kind AND l.key=i.key AND l.generation=i.generation
 WHERE i.scope=? AND i.server=? AND i.rating_key IN (` + placeholders + `)
 GROUP BY i.rating_key`
		rows, err := s.read.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var rk string
			var ts int64
			if err = rows.Scan(&rk, &ts); err != nil {
				rows.Close()
				return nil, err
			}
			out[rk] = ts
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func (s *Store) ClearOutboxKey(ctx context.Context, scope, server, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM outbox WHERE scope=? AND server=? AND key=?`, scope, server, key)
	return err
}

// UpdateWatchState updates all cached appearances of an item without replacing
// its metadata, and propagates episode watched-state transitions to parent
// season and grandparent show viewedLeafCount in the same transaction.
func (s *Store) UpdateWatchState(ctx context.Context, scope, server, key string, state progress.Snapshot) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	touched, err := s.updateWatchStateTx(ctx, tx, scope, server, key, state)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.markWatchTouched(scope, server, touched...)
	return nil
}

func (s *Store) updateWatchStateTx(ctx context.Context, tx *sql.Tx, scope, server, key string, state progress.Snapshot) ([]string, error) {
	deltasBySection := make(map[string]int, 2)
	var parentKey, grandparentKey string
	if err := updateItemsTx(ctx, tx, scope, server, key, false, func(item *media.Item, isActive bool, sec string) {
		if isActive && item.Type == "episode" {
			if _, recorded := deltasBySection[sec]; !recorded {
				wasWatched := item.ViewCount > 0
				nowWatched := state.Count > 0
				if wasWatched != nowWatched {
					if nowWatched {
						deltasBySection[sec] = 1
					} else {
						deltasBySection[sec] = -1
					}
					if parentKey == "" {
						parentKey = item.ParentRatingKey
					}
					if grandparentKey == "" {
						grandparentKey = item.GrandparentRatingKey
					}
				} else {
					deltasBySection[sec] = 0
				}
			}
		}
		item.ViewOffset = state.Offset
		item.ViewCount = state.Count
		item.LastViewedAt = state.LastViewed
	}); err != nil {
		return nil, err
	}
	hasDelta := false
	for _, d := range deltasBySection {
		if d != 0 {
			hasDelta = true
			break
		}
	}
	if hasDelta {
		adjustLeaf := func(ancestorKey string) error {
			if ancestorKey == "" {
				return nil
			}
			var fallbackDelta int
			for _, v := range deltasBySection {
				if v != 0 {
					fallbackDelta = v
					break
				}
			}
			return updateItemsTx(ctx, tx, scope, server, ancestorKey, false, func(anc *media.Item, _ bool, sec string) {
				d := deltasBySection[sec]
				if d == 0 && sec == "" {
					d = fallbackDelta
				}
				if d == 0 || (anc.ViewedLeafCount == nil && anc.LeafCount == nil) {
					return
				}
				cur := 0
				if anc.ViewedLeafCount != nil {
					cur = int(*anc.ViewedLeafCount)
				}
				next := cur + d
				if next < 0 {
					next = 0
				}
				if anc.LeafCount != nil && next > int(*anc.LeafCount) {
					next = int(*anc.LeafCount)
				}
				v := media.FlexInt(next)
				anc.ViewedLeafCount = &v
			})
		}
		if err := adjustLeaf(parentKey); err != nil {
			return nil, err
		}
		if err := adjustLeaf(grandparentKey); err != nil {
			return nil, err
		}
	}
	return []string{key, parentKey, grandparentKey}, nil
}

// UpdateUserRating updates cached copies only within the selected account/server.
func (s *Store) UpdateUserRating(ctx context.Context, scope, server, key string, rating int) error {
	if rating < -1 || rating > 10 {
		return errors.New("invalid rating")
	}
	return s.updateItems(ctx, scope, server, key, func(item *media.Item, _ bool, _ string) {
		item.UserRating = float64(max(0, rating))
	})
}

func (s *Store) updateItems(ctx context.Context, scope, server, key string, change func(*media.Item, bool, string)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = updateItemsTx(ctx, tx, scope, server, key, false, change); err != nil {
		return err
	}
	return tx.Commit()
}

func updateItemsTx(ctx context.Context, tx *sql.Tx, scope, server, key string, activeOnly bool, change func(*media.Item, bool, string)) error {
	rows, err := tx.QueryContext(ctx, `SELECT i.kind, i.key, i.generation, i.position, i.data, COALESCE(l.generation,''), COALESCE(l.section,'')
 FROM items i
 LEFT JOIN lists l ON l.scope=i.scope AND l.server=i.server AND l.kind=i.kind AND l.key=i.key
 WHERE i.scope=? AND i.server=? AND i.rating_key=?`, scope, server, key)
	if err != nil {
		return err
	}
	type row struct {
		kind, key, generation, activeGen, section string
		position                                  int
		data                                      []byte
	}
	var records []row
	for rows.Next() {
		var r row
		if err = rows.Scan(&r.kind, &r.key, &r.generation, &r.position, &r.data, &r.activeGen, &r.section); err != nil {
			rows.Close()
			return err
		}
		records = append(records, r)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, r := range records {
		isActive := r.activeGen != "" && r.generation == r.activeGen
		if activeOnly && !isActive {
			continue
		}
		var item media.Item
		if err = json.Unmarshal(r.data, &item); err != nil {
			return err
		}
		change(&item, isActive, r.section)
		b, e := json.Marshal(item)
		if e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `UPDATE items SET data=? WHERE scope=? AND server=? AND kind=? AND key=? AND generation=? AND position=?`, b, scope, server, r.kind, r.key, r.generation, r.position); e != nil {
			return e
		}
		if isActive && (r.kind == "movie" || r.kind == "show") {
			watched, inProgress := watchFlags(r.kind, item.ViewCount, item.ViewOffset, item.LeafCount, item.ViewedLeafCount)
			prog := watchProgressPct(r.kind, item.ViewCount, item.ViewOffset, item.Duration, item.LeafCount, item.ViewedLeafCount)
			if _, e = tx.ExecContext(ctx, `UPDATE item_meta SET watched=?, in_progress=?, progress=? WHERE scope=? AND server=? AND kind=? AND key=? AND position=? AND rating_key=?`, watched, inProgress, prog, scope, server, r.kind, r.key, r.position, key); e != nil {
				return e
			}
		}
	}
	return nil
}

func (s *Store) ClearUncommitted(ctx context.Context) error {
	return clearUncommittedDB(ctx, s.db)
}

func clearUncommittedDB(ctx context.Context, db *sql.DB) error {
	var hasNew int
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pending_scan_lists LIMIT 1)`).Scan(&hasNew); err != nil {
		return err
	}
	if hasNew == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT p.generation, p.scope, p.server, p.kind, p.key FROM pending_scan_lists p
 WHERE NOT EXISTS (SELECT 1 FROM lists l WHERE l.scope=p.scope AND l.server=p.server AND l.kind=p.kind AND l.key=p.key AND l.generation=p.generation)`)
	if err != nil {
		return err
	}
	type orphan struct{ gen, scope, server, kind, key string }
	var orphans []orphan
	for rows.Next() {
		var o orphan
		if err = rows.Scan(&o.gen, &o.scope, &o.server, &o.kind, &o.key); err != nil {
			rows.Close()
			return err
		}
		orphans = append(orphans, o)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(orphans) > 0 {
		del, err := tx.PrepareContext(ctx, `DELETE FROM items WHERE scope=? AND server=? AND kind=? AND key=? AND generation=?`)
		if err != nil {
			return err
		}
		for _, o := range orphans {
			if _, err = del.ExecContext(ctx, o.scope, o.server, o.kind, o.key, o.gen); err != nil {
				del.Close()
				return err
			}
		}
		del.Close()
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM pending_scan_lists`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeltaState(ctx context.Context, scope, server, section string) (checkpoint, fullAt int64, marker string, err error) {
	err = s.read.QueryRowContext(ctx, `SELECT d.checkpoint,s.completed,d.marker FROM sync_delta d JOIN sync_sections s ON s.scope=d.scope AND s.server=d.server AND s.section=d.section WHERE d.scope=? AND d.server=? AND d.section=?`, scope, server, section).Scan(&checkpoint, &fullAt, &marker)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, "", nil
	}
	return
}

// InitialSyncProgress reports how many selected movie/show libraries have
// completed at least one full sync. onlineOnly is true when local sync is
// disabled or not yet configured.
func (s *Store) InitialSyncProgress(ctx context.Context, scope, server string) (done, total int, onlineOnly bool, err error) {
	if scope == "" || server == "" {
		return 0, 0, true, nil
	}
	selected, configured, err := s.Selection(ctx, scope, server)
	if err != nil {
		return 0, 0, false, err
	}
	if !configured || (selected != nil && len(selected) == 0) {
		return 0, 0, true, nil
	}
	_, sections, err := s.Libraries(ctx, scope, server)
	if errors.Is(err, ErrMissing) {
		return 0, 0, true, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	wanted := make(map[string]bool, len(sections))
	for _, sec := range sections {
		if (sec.Type == "movie" || sec.Type == "show") && selected.Includes(sec.Key) {
			wanted[sec.Key] = true
		}
	}
	total = len(wanted)
	if total == 0 {
		return 0, 0, false, nil
	}
	rows, err := s.read.QueryContext(ctx, `SELECT section FROM sync_sections WHERE scope=? AND server=?`, scope, server)
	if err != nil {
		return 0, 0, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			return 0, 0, false, err
		}
		if wanted[key] {
			done++
		}
	}
	return done, total, false, rows.Err()
}
func (s *Store) FinishDelta(ctx context.Context, scope, server, section, marker string, checkpoint int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sync_delta SET marker=?,checkpoint=? WHERE scope=? AND server=? AND section=?`, marker, checkpoint, scope, server, section)
	return err
}

// A nil selection includes future libraries. An explicit empty selection is online-only.
type Selection []string

func (s Selection) Includes(key string) bool {
	if s == nil {
		return true
	}
	for _, id := range s {
		if id == key {
			return true
		}
	}
	return false
}

func (s *Store) Selection(ctx context.Context, scope, server string) (Selection, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	ck := scopeServerKey(scope, server)
	s.metaMu.RLock()
	if entry, ok := s.selCache[ck]; ok {
		s.metaMu.RUnlock()
		return slices.Clone(entry.sel), entry.configured, nil
	}
	gen := s.metaGen
	s.metaMu.RUnlock()
	var raw string
	err := s.read.QueryRowContext(ctx, "SELECT selection FROM sync_preferences WHERE scope=? AND server=?", scope, server).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		s.metaMu.Lock()
		if s.metaGen == gen {
			if s.selCache == nil {
				s.selCache = make(map[string]cachedSelection, 4)
			}
			s.selCache[ck] = cachedSelection{sel: nil, configured: false}
		}
		s.metaMu.Unlock()
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var selected Selection
	if err = json.Unmarshal([]byte(raw), &selected); err != nil {
		return nil, false, err
	}
	s.metaMu.Lock()
	if s.metaGen == gen {
		if s.selCache == nil {
			s.selCache = make(map[string]cachedSelection, 4)
		}
		s.selCache[ck] = cachedSelection{sel: slices.Clone(selected), configured: true}
	}
	s.metaMu.Unlock()
	return selected, true, nil
}
func (s *Store) SetSelection(ctx context.Context, scope, server string, selected Selection) error {
	if scope == "" || server == "" {
		return errors.New("missing account or server")
	}
	raw, err := json.Marshal(selected)
	if err != nil {
		return err
	}
	ck := scopeServerKey(scope, server)
	s.metaMu.Lock()
	s.metaGen++
	delete(s.selCache, ck)
	s.metaMu.Unlock()
	_, err = s.db.ExecContext(ctx, "INSERT INTO sync_preferences VALUES(?,?,?) ON CONFLICT(scope,server) DO UPDATE SET selection=excluded.selection", scope, server, string(raw))
	s.metaMu.Lock()
	s.metaGen++
	if err == nil {
		if s.selCache == nil {
			s.selCache = make(map[string]cachedSelection, 4)
		}
		s.selCache[ck] = cachedSelection{sel: slices.Clone(selected), configured: true}
	} else {
		delete(s.selCache, ck)
	}
	s.metaMu.Unlock()
	return err
}
