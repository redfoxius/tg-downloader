package web

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/redfoxius/tg-downloader/internal/reader"
	"github.com/redfoxius/tg-downloader/internal/storage"
	"github.com/redfoxius/tg-downloader/internal/telegram"
)

type cacheView struct {
	Channel   telegram.Channel
	Usage     reader.Usage
	Sealed    int64
	LimitMB   int
	Notice    string
	Human     func(int64) string
	Protected bool
}

type cacheRow struct {
	Channel storage.Channel
	Usage   reader.Usage
	Sealed  int64
	LimitMB int
}

func (s *Server) channelDir(ch telegram.Channel) string {
	return storage.ChannelDir(s.cfg.DataDir, ch.ID, ch.Username)
}

// enforceCacheLimit evicts least recently used files when the channel's cache is over its limit.
func (s *Server) enforceCacheLimit(ctx context.Context, ch telegram.Channel) {
	mb, err := s.store.CacheLimitMB(ctx, ch.ID)
	if err != nil || mb <= 0 {
		return
	}
	if _, err := reader.Evict(ctx, s.store, ch.ID, s.channelDir(ch), int64(mb)<<20); err != nil {
		log.Printf("cache of channel %d: %v", ch.ID, err)
	}
}

func (s *Server) cachePage(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.channel(w, r)
	if !ok {
		return
	}
	u, err := reader.DiskUsage(s.channelDir(ch))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sealed, err := s.store.SealedBytes(r.Context(), ch.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	mb, err := s.store.CacheLimitMB(r.Context(), ch.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	render(w, "cache.html", cacheView{Channel: ch, Usage: u, Sealed: sealed, LimitMB: mb,
		Notice: r.URL.Query().Get("notice"), Human: humanOrZero})
}

// cacheAction saves the limit or clears part of the channel's cache.
func (s *Server) cacheAction(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.channel(w, r)
	if !ok {
		return
	}
	back := fmt.Sprintf("/channel/%d/cache", ch.ID)
	done := func(msg string) { http.Redirect(w, r, back+"?notice="+url.QueryEscape(msg), http.StatusSeeOther) }
	ctx, dir := r.Context(), s.channelDir(ch)
	var err error
	switch r.PathValue("action") {
	case "limit":
		mb, perr := strconv.Atoi(strings.TrimSpace(r.FormValue("limit_mb")))
		if perr != nil || mb < 0 {
			done("The limit must be a whole number of MB, 0 for no limit.")
			return
		}
		if err = s.store.SetCacheLimitMB(ctx, ch.ID, mb); err == nil {
			var freed int64
			freed, err = reader.Evict(ctx, s.store, ch.ID, dir, int64(mb)<<20)
			if err == nil {
				msg := "Limit saved."
				if freed > 0 {
					msg += " Freed " + humanOrZero(freed) + "."
				}
				done(msg)
				return
			}
		}
	case "clear-files":
		if err = reader.ClearCache(ctx, s.store, ch.ID, dir); err == nil {
			done("Cached files removed. Archived files were kept.")
			return
		}
	case "clear-protected":
		if err = s.store.ClearSealedChannel(ctx, ch.ID); err == nil {
			done("Encrypted text of protected posts removed. It loads again the next time you open the channel online.")
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	done(err.Error())
}

// cacheOverview lists every channel in the archive with the size of its cache.
func (s *Server) cacheOverview(w http.ResponseWriter, r *http.Request) {
	chans, err := s.store.KnownChannels(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var rows []cacheRow
	var total int64
	for _, c := range chans {
		u, _ := reader.DiskUsage(storage.ChannelDir(s.cfg.DataDir, c.ID, c.Username))
		sealed, _ := s.store.SealedBytes(r.Context(), c.ID)
		mb, _ := s.store.CacheLimitMB(r.Context(), c.ID)
		rows = append(rows, cacheRow{Channel: c, Usage: u, Sealed: sealed, LimitMB: mb})
		total += u.CacheTotal() + sealed
	}
	render(w, "caches.html", map[string]any{"Rows": rows, "Total": total, "Memory": s.stream.MemoryUsed(), "Human": humanOrZero})
}

func humanOrZero(n int64) string {
	if n <= 0 {
		return "0"
	}
	return humanSize(n)
}
