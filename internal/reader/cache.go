package reader

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/redfoxius/tg-downloader/internal/storage"
)

// busyFor protects files a player may still be writing or reading from eviction.
const busyFor = 2 * time.Minute

// Usage is what a channel's folders hold on disk.
type Usage struct {
	CacheFiles   int   // complete files in cache/
	CacheBytes   int64 // complete files in cache/
	PartialBytes int64 // pieces of files still being fetched (.part and .chunks)
	ArchiveBytes int64 // files downloaded by the Archive job (media/), never evicted
}

// CacheTotal is what counts against the channel's cache limit.
func (u Usage) CacheTotal() int64 { return u.CacheBytes + u.PartialBytes }

// DiskUsage measures <channelDir>/cache and <channelDir>/media.
func DiskUsage(channelDir string) (Usage, error) {
	var u Usage
	for _, e := range cacheEntries(channelDir) {
		if e.partial {
			u.PartialBytes += e.size
		} else {
			u.CacheFiles++
			u.CacheBytes += e.size
		}
	}
	err := filepath.WalkDir(filepath.Join(channelDir, "media"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			u.ArchiveBytes += info.Size()
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return u, err
}

type cacheEntry struct {
	name    string // file name in cache/
	base    string // name without .part/.chunks
	size    int64
	mod     time.Time
	partial bool
}

func cacheEntries(channelDir string) []cacheEntry {
	list, err := os.ReadDir(filepath.Join(channelDir, "cache"))
	if err != nil {
		return nil
	}
	var out []cacheEntry
	for _, d := range list {
		info, err := d.Info()
		if err != nil || d.IsDir() {
			continue
		}
		e := cacheEntry{name: d.Name(), base: d.Name(), size: info.Size(), mod: info.ModTime()}
		for _, suf := range []string{".chunks", ".part"} { // <name>.part and <name>.chunks
			if strings.HasSuffix(e.base, suf) {
				e.base, e.partial = strings.TrimSuffix(e.base, suf), true
			}
		}
		out = append(out, e)
	}
	return out
}

// Evict removes the least recently used files of the channel's cache until it fits limit bytes
// (0 = no limit). Complete files are marked not downloaded again, so they are fetched on the
// next view. Files used in the last two minutes are kept, so a playing video is not cut.
func Evict(ctx context.Context, st *storage.Store, channelID int64, channelDir string, limit int64) (freed int64, err error) {
	if limit <= 0 {
		return 0, nil
	}
	entries := cacheEntries(channelDir)
	var total int64
	groups := map[string]*group{}
	for _, e := range entries {
		total += e.size
		g := groups[e.base]
		if g == nil {
			g = &group{base: e.base}
			groups[e.base] = g
		}
		g.entries = append(g.entries, e)
		g.size += e.size
		if e.mod.After(g.mod) {
			g.mod = e.mod
		}
	}
	if total <= limit {
		return 0, nil
	}
	list := make([]*group, 0, len(groups))
	for _, g := range groups {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].mod.Before(list[j].mod) })
	var forgotten []string
	for _, g := range list {
		if total <= limit {
			break
		}
		if time.Since(g.mod) < busyFor {
			continue
		}
		for _, e := range g.entries {
			if err := os.Remove(filepath.Join(channelDir, "cache", e.name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return freed, err
			}
			if !e.partial {
				forgotten = append(forgotten, path.Join("cache", e.name))
			}
		}
		total -= g.size
		freed += g.size
	}
	return freed, st.ForgetCachedFiles(ctx, channelID, forgotten)
}

type group struct {
	base    string
	entries []cacheEntry
	size    int64
	mod     time.Time
}

// ClearCache removes every file of the channel's reader cache. Archived files stay.
func ClearCache(ctx context.Context, st *storage.Store, channelID int64, channelDir string) error {
	if err := os.RemoveAll(filepath.Join(channelDir, "cache")); err != nil {
		return err
	}
	return st.ForgetCachedFiles(ctx, channelID, nil)
}

// touch marks a cached file as just used, for least-recently-used eviction.
func touch(p string) {
	now := time.Now()
	_ = os.Chtimes(p, now, now)
}
