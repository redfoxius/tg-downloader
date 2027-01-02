package reader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redfoxius/tg-downloader/internal/storage"
	"github.com/redfoxius/tg-downloader/internal/telegram"
)

// Chunker reads one file at any ChunkSize-aligned offset; *telegram.FileReader satisfies it.
type Chunker interface {
	Chunk(ctx context.Context, offset int64) ([]byte, error)
}

// Opener opens a Chunker for a file; satisfied by telegram.Source (through OpenerFunc).
type Opener interface {
	Open(ref telegram.MediaRef) Chunker
}

// OpenerFunc adapts a function to Opener.
type OpenerFunc func(ref telegram.MediaRef) Chunker

func (f OpenerFunc) Open(ref telegram.MediaRef) Chunker { return f(ref) }

// Media serves files to the client and caches them per channel under <channel dir>/cache.
//
// A file is fetched from Telegram on first view, in ChunkSize pieces and only the pieces a
// request needs, so a video plays and seeks before it is fully downloaded. Pieces are written
// into a sparse <name>.part with a <name>.chunks map (one byte per piece); once every piece is
// there the file is renamed to cache/<name> and marked done, so the Archive job and the offline
// site reuse it. A file that is already done (in media/ or cache/) is served from disk.
type Media struct {
	Src   Opener
	Store *storage.Store

	mu    sync.Mutex
	files map[int64]*cached // by media row id
}

type cached struct {
	mu   sync.Mutex
	r    Chunker
	used time.Time
}

const cs = telegram.ChunkSize

// smallFile is fetched whole before serving: photos (their size is advisory), unknown sizes
// and small documents.
func smallFile(m storage.Media) bool {
	return m.Kind == "photo" || m.Size <= 0 || m.Size <= 4*cs
}

// Serve writes the file (or the requested byte range) to w.
func (c *Media) Serve(w http.ResponseWriter, r *http.Request, ch telegram.Channel, channelDir string, m storage.Media) {
	if m.Mime != "" {
		w.Header().Set("Content-Type", m.Mime)
	}
	if m.Status == "done" && m.Path != "" {
		full := filepath.Join(channelDir, filepath.FromSlash(m.Path))
		if f, err := os.Open(full); err == nil {
			defer f.Close()
			if strings.HasPrefix(m.Path, "cache/") {
				touch(full)
			}
			st, _ := f.Stat()
			http.ServeContent(w, r, m.FileName, st.ModTime(), f)
			return
		}
	}
	ent := c.entry(ch, m)
	rel := path.Join("cache", storage.MediaFileName(m))
	final := filepath.Join(channelDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if smallFile(m) {
		b, err := c.whole(r.Context(), ent, m, final, rel)
		if err != nil {
			httpErr(w, r, err)
			return
		}
		http.ServeContent(w, r, m.FileName, time.Now(), bytes.NewReader(b))
		return
	}
	c.stream(w, r, ent, m, final, rel)
}

func (c *Media) entry(ch telegram.Channel, m storage.Media) *cached {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.files == nil {
		c.files = map[int64]*cached{}
	}
	for id, e := range c.files { // forget idle readers so file locations do not pile up
		if time.Since(e.used) > 30*time.Minute {
			delete(c.files, id)
		}
	}
	e := c.files[m.ID]
	if e == nil {
		e = &cached{r: c.Src.Open(telegram.MediaRef{
			Channel: ch, OwnerKind: m.OwnerKind, OwnerID: m.OwnerID, PostID: m.PostID, TGMediaID: m.TGMediaID,
		})}
		c.files[m.ID] = e
	}
	e.used = time.Now()
	return e
}

// whole fetches the complete file (or reads it if another request already finished it).
func (c *Media) whole(ctx context.Context, e *cached, m storage.Media, final, rel string) ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if b, err := os.ReadFile(final); err == nil {
		return b, nil
	}
	var buf bytes.Buffer
	for off := int64(0); ; off += cs {
		b, err := e.r.Chunk(ctx, off)
		if err != nil {
			return nil, err
		}
		buf.Write(b)
		if len(b) < cs {
			break
		}
	}
	if err := writeFile(final, buf.Bytes()); err != nil {
		return nil, err
	}
	return buf.Bytes(), c.Store.SetMediaDone(context.WithoutCancel(ctx), m.ID, rel)
}

func writeFile(name string, b []byte) error {
	tmp := name + ".part"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, name)
}

// stream answers a (range) request for a large file piece by piece, fetching missing pieces.
func (c *Media) stream(w http.ResponseWriter, r *http.Request, e *cached, m storage.Media, final, rel string) {
	start, end, partial, ok := parseRange(r.Header.Get("Range"), m.Size)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", m.Size))
		http.Error(w, "invalid range", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	h.Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	if partial {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, m.Size))
	}
	if r.Method == http.MethodHead {
		if partial {
			w.WriteHeader(http.StatusPartialContent)
		}
		return
	}
	// Fetch the first piece before answering, so an error can still be reported as such.
	first, err := c.piece(r.Context(), e, m, start/cs, final, rel)
	if err != nil {
		httpErr(w, r, err)
		return
	}
	if partial {
		w.WriteHeader(http.StatusPartialContent)
	}
	for i, b := start/cs, first; ; i++ {
		lo, hi := max(start-i*cs, 0), min(end-i*cs+1, int64(len(b)))
		if lo < hi {
			if _, err := w.Write(b[lo:hi]); err != nil {
				return // the player went away (seek, close)
			}
		}
		if (i+1)*cs > end {
			return
		}
		if b, err = c.piece(r.Context(), e, m, i+1, final, rel); err != nil {
			return // headers are sent: all we can do is cut the response short
		}
	}
}

// piece returns piece i of the file, from disk if present, else from Telegram (and stores it).
func (c *Media) piece(ctx context.Context, e *cached, m storage.Media, i int64, final, rel string) ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := (m.Size + cs - 1) / cs
	want := min(int64(cs), m.Size-i*cs)
	if f, err := os.Open(final); err == nil { // complete already
		defer f.Close()
		b := make([]byte, want)
		_, err := f.ReadAt(b, i*cs)
		return b, err
	}
	part, mapFile := final+".part", final+".chunks"
	have, err := os.ReadFile(mapFile)
	if err != nil || int64(len(have)) != n {
		have = make([]byte, n)
	}
	f, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if have[i] == 1 {
		b := make([]byte, want)
		if _, err := f.ReadAt(b, i*cs); err == nil {
			return b, nil
		}
	}
	b, err := e.r.Chunk(ctx, i*cs)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) != want {
		return nil, fmt.Errorf("piece %d: got %d bytes, expected %d", i, len(b), want)
	}
	if _, err := f.WriteAt(b, i*cs); err != nil {
		return nil, err
	}
	have[i] = 1
	if err := os.WriteFile(mapFile, have, 0o644); err != nil {
		return nil, err
	}
	if bytes.IndexByte(have, 0) < 0 { // last missing piece: the file is complete
		if err := f.Sync(); err != nil {
			return nil, err
		}
		f.Close()
		if err := os.Rename(part, final); err != nil {
			return nil, err
		}
		_ = os.Remove(mapFile)
		if err := c.Store.SetMediaDone(context.WithoutCancel(ctx), m.ID, rel); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// parseRange handles a single "bytes=a-b", "bytes=a-" or "bytes=-n" range. Without a header (or
// with several ranges, which players do not send) the whole file is served.
func parseRange(h string, size int64) (start, end int64, partial, ok bool) {
	if h == "" || strings.Contains(h, ",") || !strings.HasPrefix(h, "bytes=") {
		return 0, size - 1, false, size > 0
	}
	a, b, found := strings.Cut(strings.TrimPrefix(h, "bytes="), "-")
	if !found {
		return 0, 0, false, false
	}
	var err error
	switch {
	case a == "": // suffix: the last n bytes
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n <= 0 {
			return 0, 0, false, false
		}
		return max(size-n, 0), size - 1, true, true
	default:
		if start, err = strconv.ParseInt(a, 10, 64); err != nil || start >= size {
			return 0, 0, false, false
		}
		end = size - 1
		if b != "" {
			if end, err = strconv.ParseInt(b, 10, 64); err != nil || end < start {
				return 0, 0, false, false
			}
			end = min(end, size-1)
		}
		return start, end, true, true
	}
}

func httpErr(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
		return
	}
	http.Error(w, err.Error(), http.StatusBadGateway)
}
