// Package posters owns CineBridge's optional, bounded poster thumbnails.
// It has no dependency on a media centre, its skin or its texture database.
package posters

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	Limit     = 512 << 20
	LogoLimit = 96 << 20
	Reserve   = 1 << 30
	maxInput  = 6 << 20
)

var ErrSpace = errors.New("poster space limit reached")

type Cache struct {
	root      string
	logos     string
	logoLimit int64
	logoMu    sync.Mutex
	logoInit  bool
	logoUsed  int64
	logoFiles map[string]string
	hashes    sync.Map
}

func (c *Cache) logoCap() int64 {
	if c.logoLimit > 0 {
		return c.logoLimit
	}
	return LogoLimit
}

func New(profile string) *Cache {
	return &Cache{root: filepath.Join(profile, "posters"), logos: filepath.Join(profile, "logos")}
}
func hash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func (c *Cache) cachedHash(s string) string {
	if v, ok := c.hashes.Load(s); ok {
		return v.(string)
	}
	h := hash(s)
	c.hashes.Store(s, h)
	return h
}
func (c *Cache) folder(scope, server string) string {
	return filepath.Join(c.root, c.cachedHash(scope), c.cachedHash(server))
}
func (c *Cache) Clear(scope string) error {
	hScope := c.cachedHash(scope)
	scopeDir := filepath.Join(c.logos, hScope)
	c.logoMu.Lock()
	c.logoInit = false
	c.logoUsed = 0
	c.logoFiles = nil
	c.logoMu.Unlock()
	return errors.Join(os.RemoveAll(filepath.Join(c.root, hScope)), os.RemoveAll(scopeDir))
}
func isHex32(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < 32; i++ {
		ch := id[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
			return false
		}
	}
	return true
}
func (c *Cache) logoBase(scope, server, id string) string {
	if scope == "" || server == "" || !isHex32(id) {
		return ""
	}
	return filepath.Join(c.logos, c.cachedHash(scope), c.cachedHash(server), strings.ToLower(id))
}
func (c *Cache) LogoFile(scope, server, id string) string {
	base := c.logoBase(scope, server, id)
	if base == "" {
		return ""
	}
	c.logoMu.Lock()
	c.initLogoUsageLocked()
	path := c.logoFiles[base]
	c.logoMu.Unlock()
	return path
}
func (c *Cache) initLogoUsageLocked() {
	if c.logoInit {
		return
	}
	var used int64
	files := make(map[string]string, 256)
	_ = filepath.WalkDir(c.logos, func(p string, d fs.DirEntry, e error) error {
		if e != nil || d.IsDir() {
			return nil
		}
		ext := filepath.Ext(p)
		if (ext == ".png" || ext == ".webp" || ext == ".jpg") && !strings.HasPrefix(d.Name(), ".partial-") {
			if info, ie := d.Info(); ie == nil && info.Mode().IsRegular() && info.Size() > 0 {
				used += blocks(info.Size())
				files[strings.TrimSuffix(p, ext)] = p
			}
		} else if info, ie := d.Info(); ie == nil {
			used += blocks(info.Size())
		}
		return nil
	})
	c.logoUsed = used
	c.logoFiles = files
	c.logoInit = true
}

func (c *Cache) evictLogosLocked(needed int64) {
	type logoEntry struct {
		path  string
		base  string
		size  int64
		mtime time.Time
	}
	var entries []logoEntry
	var total int64
	files := make(map[string]string, 256)
	_ = filepath.WalkDir(c.logos, func(p string, d fs.DirEntry, e error) error {
		if e != nil || d.IsDir() {
			return nil
		}
		if info, ie := d.Info(); ie == nil {
			sz := blocks(info.Size())
			total += sz
			ext := filepath.Ext(p)
			base := strings.TrimSuffix(p, ext)
			if (ext == ".png" || ext == ".webp" || ext == ".jpg") && !strings.HasPrefix(d.Name(), ".partial-") && info.Size() > 0 {
				files[base] = p
			}
			entries = append(entries, logoEntry{path: p, base: base, size: sz, mtime: info.ModTime()})
		}
		return nil
	})
	c.logoUsed = total
	c.logoFiles = files
	c.logoInit = true
	// Evict oldest files down to 7/8 of logoCap (or enough for needed) to avoid thrashing.
	limit := c.logoCap()
	target := limit * 7 / 8
	if limit-needed < target {
		target = limit - needed
	}
	if target < 0 {
		target = 0
	}
	if c.logoUsed <= target {
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].mtime.Before(entries[j].mtime) })
	for _, entry := range entries {
		if c.logoUsed <= target {
			break
		}
		if os.Remove(entry.path) == nil {
			delete(c.logoFiles, entry.base)
			c.logoUsed -= entry.size
			if c.logoUsed < 0 {
				c.logoUsed = 0
			}
		}
	}
}

func (c *Cache) SaveLogo(scope, server, id string, data []byte) (string, error) {
	if len(data) == 0 || len(data) > 2<<20 {
		return "", fs.ErrInvalid
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 4096 || cfg.Height > 4096 {
		return "", fs.ErrInvalid
	}
	var ext string
	switch format {
	case "png":
		ext = ".png"
	case "jpeg":
		ext = ".jpg"
	case "webp":
		ext = ".webp"
	default:
		return "", fs.ErrInvalid
	}
	base := c.logoBase(scope, server, id)
	if base == "" {
		return "", fs.ErrInvalid
	}
	target := base + ext
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil || uint64(st.Bavail)*uint64(st.Bsize) <= Reserve+uint64(len(data)) {
		return "", ErrSpace
	}
	newBlocks := blocks(int64(len(data)))
	c.logoMu.Lock()
	defer c.logoMu.Unlock()
	c.initLogoUsageLocked()
	var replacedBlocks int64
	if info, se := os.Stat(target); se == nil && info.Mode().IsRegular() {
		replacedBlocks += blocks(info.Size())
	}
	limit := c.logoCap()
	delta := newBlocks - replacedBlocks
	if delta > 0 && c.logoUsed+delta > limit {
		c.evictLogosLocked(newBlocks)
		if c.logoUsed+newBlocks-replacedBlocks > limit {
			return "", ErrSpace
		}
	}
	tmp, err := os.CreateTemp(dir, ".partial-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return "", err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), target); err != nil {
		return "", err
	}
	if c.logoFiles == nil {
		c.logoFiles = make(map[string]string, 16)
	}
	c.logoFiles[base] = target
	c.logoUsed += newBlocks - replacedBlocks
	if c.logoUsed < 0 {
		c.logoUsed = 0
	}
	return target, nil
}
func (c *Cache) Path(scope, server, id string) string {
	if scope == "" || server == "" || !isHex32(id) {
		return ""
	}
	return filepath.Join(c.folder(scope, server), strings.ToLower(id)+".jpg")
}

// Only one producer runs at a time. Account for other servers too, and
// reserve at least one block per file even for very small images.
type Batch struct {
	dir  string
	used int64
	Have map[string]bool
}

func blocks(n int64) int64 { return (n + 4095) / 4096 * 4096 }
func (c *Cache) Begin(ctx context.Context, scope, server string, keep map[string]bool) (*Batch, error) {
	if scope == "" || server == "" {
		return nil, fs.ErrInvalid
	}
	b := &Batch{dir: c.folder(scope, server), Have: make(map[string]bool, len(keep))}
	if err := os.MkdirAll(b.dir, 0700); err != nil {
		return nil, err
	}
	err := filepath.WalkDir(c.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if filepath.Dir(path) == b.dir && (strings.HasPrefix(name, ".partial-") || (strings.HasSuffix(name, ".jpg") && !keep[strings.TrimSuffix(name, ".jpg")])) {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		}
		if strings.HasPrefix(name, ".partial-") {
			return nil
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		if filepath.Dir(path) == b.dir && strings.HasSuffix(name, ".jpg") && info.Size() > 0 {
			b.Have[strings.TrimSuffix(name, ".jpg")] = true
		}
		b.used += blocks(info.Size())
		return nil
	})
	return b, err
}
func (b *Batch) Space() bool {
	var st syscall.Statfs_t
	return b.used < Limit && syscall.Statfs(b.dir, &st) == nil && uint64(st.Bavail)*uint64(st.Bsize) > Reserve+(256<<10)
}
func (b *Batch) Save(ctx context.Context, id string, r io.Reader) error {
	if len(id) != 32 {
		return fs.ErrInvalid
	}
	if _, err := hex.DecodeString(id); err != nil {
		return fs.ErrInvalid
	}
	if !b.Space() {
		return ErrSpace
	}
	data, err := thumbnail(r)
	if err != nil {
		return err
	}
	if b.used+blocks(int64(len(data))) > Limit || !b.Space() {
		return ErrSpace
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	tmp, err := os.CreateTemp(b.dir, ".partial-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, e := tmp.Write(data)
	if err = errors.Join(e, tmp.Close(), ctx.Err()); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), filepath.Join(b.dir, id+".jpg")); err == nil {
		b.used += blocks(int64(len(data)))
	}
	return err
}

func thumbnail(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxInput+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxInput {
		return nil, fs.ErrInvalid
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	w, h := config.Width, config.Height
	if w <= 0 || h <= 0 || w > 4096 || h > 4096 || w*h > 6_000_000 {
		return nil, fs.ErrInvalid
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	scale := min(1., 360./float64(w), 540./float64(h))
	dst := image.NewRGBA(image.Rect(0, 0, max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale))))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	var out bytes.Buffer
	if err = jpeg.Encode(&out, dst, &jpeg.Options{Quality: 78}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Avatar shares the account's logout cleanup, outside any library's eviction set.
func (c *Cache) Avatar(ctx context.Context, scope string, fetch func(context.Context) (io.ReadCloser, error)) (string, error) {
	if scope == "" {
		return "", fs.ErrInvalid
	}
	const id = "00000000000000000000000000000000"
	path := c.Path(scope, "account", id)
	stale := false
	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		if time.Since(info.ModTime()) < 24*time.Hour {
			return path, nil
		}
		stale = true
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r, err := fetch(ctx)
	if err != nil {
		if stale {
			return path, nil
		}
		return "", err
	}
	defer r.Close()
	data, err := thumbnail(r)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".partial-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, e := tmp.Write(data)
	if err = errors.Join(e, tmp.Close(), ctx.Err()); err != nil {
		return "", err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}
