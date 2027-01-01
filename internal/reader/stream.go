package reader

import (
	"bytes"
	"container/list"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/redfoxius/tg-downloader/internal/telegram"
)

// Stream serves files of protected messages the way Telegram asks clients to: they are never
// written to disk. Videos are streamed piece by piece from Telegram, photos and small files are
// kept in memory, and recently used pieces stay in a bounded in-memory cache so seeking back does
// not refetch them. Responses are marked inline and not cacheable.
type Stream struct {
	Src      Opener
	MaxBytes int64 // memory cache limit; 0 = 128 MB

	mu      sync.Mutex
	readers map[telegram.MediaRef]*cached
	lru     *list.List // front = most recent; values are *memPiece
	index   map[pieceKey]*list.Element
	size    int64
}

type pieceKey struct {
	ref   telegram.MediaRef
	piece int64 // -1 = the whole file
}

type memPiece struct {
	key  pieceKey
	data []byte
}

// Serve writes the protected file m (or the requested range).
func (s *Stream) Serve(w http.ResponseWriter, r *http.Request, ref telegram.MediaRef, m telegram.Media) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Disposition", "inline")
	h.Set("X-Content-Type-Options", "nosniff")
	if m.Mime != "" {
		h.Set("Content-Type", m.Mime)
	}
	e := s.reader(ref)
	if m.Kind == "photo" || m.Size <= 0 || m.Size <= 4*cs {
		b, err := s.get(r.Context(), e, pieceKey{ref, -1}, func(ctx context.Context) ([]byte, error) {
			var buf bytes.Buffer
			for off := int64(0); ; off += cs {
				b, err := e.r.Chunk(ctx, off)
				if err != nil {
					return nil, err
				}
				buf.Write(b)
				if len(b) < cs {
					return buf.Bytes(), nil
				}
			}
		})
		if err != nil {
			httpErr(w, r, err)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
		return
	}
	piece := func(i int64) ([]byte, error) {
		return s.get(r.Context(), e, pieceKey{ref, i}, func(ctx context.Context) ([]byte, error) {
			b, err := e.r.Chunk(ctx, i*cs)
			if err == nil && int64(len(b)) != min(int64(cs), m.Size-i*cs) {
				err = fmt.Errorf("piece %d: got %d bytes", i, len(b))
			}
			return b, err
		})
	}
	serveRanges(w, r, m.Size, piece)
}

func (s *Stream) reader(ref telegram.MediaRef) *cached {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readers == nil {
		s.readers, s.index, s.lru = map[telegram.MediaRef]*cached{}, map[pieceKey]*list.Element{}, list.New()
	}
	for k, e := range s.readers {
		if time.Since(e.used) > 30*time.Minute {
			delete(s.readers, k)
		}
	}
	e := s.readers[ref]
	if e == nil {
		e = &cached{r: s.Src.Open(ref)}
		s.readers[ref] = e
	}
	e.used = time.Now()
	return e
}

// get returns a piece from memory or fetches it (one fetch per file at a time).
func (s *Stream) get(ctx context.Context, e *cached, k pieceKey, fetch func(context.Context) ([]byte, error)) ([]byte, error) {
	if b, ok := s.lookup(k); ok {
		return b, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if b, ok := s.lookup(k); ok { // another request fetched it meanwhile
		return b, nil
	}
	b, err := fetch(ctx)
	if err != nil {
		return nil, err
	}
	s.store(k, b)
	return b, nil
}

func (s *Stream) lookup(k pieceKey) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.index[k]; ok {
		s.lru.MoveToFront(el)
		return el.Value.(*memPiece).data, true
	}
	return nil, false
}

func (s *Stream) store(k pieceKey, b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := s.MaxBytes
	if limit <= 0 {
		limit = 128 << 20
	}
	if int64(len(b)) > limit {
		return
	}
	s.index[k] = s.lru.PushFront(&memPiece{key: k, data: b})
	s.size += int64(len(b))
	for s.size > limit {
		el := s.lru.Back()
		p := el.Value.(*memPiece)
		s.lru.Remove(el)
		delete(s.index, p.key)
		s.size -= int64(len(p.data))
	}
}

// MemoryUsed is the size of the in-memory piece cache, in bytes.
func (s *Stream) MemoryUsed() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.size
}

// serveRanges answers a (range) request for a file of the given size, piece by piece.
func serveRanges(w http.ResponseWriter, r *http.Request, size int64, piece func(i int64) ([]byte, error)) {
	start, end, partial, ok := parseRange(r.Header.Get("Range"), size)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		http.Error(w, "invalid range", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	h.Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	if partial {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	}
	if r.Method == http.MethodHead {
		if partial {
			w.WriteHeader(http.StatusPartialContent)
		}
		return
	}
	first, err := piece(start / cs)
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
				return
			}
		}
		if (i+1)*cs > end {
			return
		}
		if b, err = piece(i + 1); err != nil {
			return
		}
	}
}
