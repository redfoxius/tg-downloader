package reader

import (
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/redfoxius/tg-downloader/internal/storage"
	"github.com/redfoxius/tg-downloader/internal/telegram"
)

// fakeFile serves chunks of data and records which offsets were requested from "Telegram".
type fakeFile struct {
	data []byte
	mu   sync.Mutex
	got  []int64
}

func (f *fakeFile) Chunk(_ context.Context, off int64) ([]byte, error) {
	f.mu.Lock()
	f.got = append(f.got, off)
	f.mu.Unlock()
	end := min(off+cs, int64(len(f.data)))
	return append([]byte(nil), f.data[off:end]...), nil
}

func newMedia(t *testing.T, f *fakeFile, m storage.Media) (*Media, *storage.Store, storage.Media, string) {
	t.Helper()
	st, err := storage.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if err := st.AddMedia(ctx, m); err != nil {
		t.Fatal(err)
	}
	list, _ := st.PendingMedia(ctx, m.ChannelID)
	m, _ = st.MediaByID(ctx, list[0].ID)
	c := &Media{Src: OpenerFunc(func(telegram.MediaRef) Chunker { return f }), Store: st}
	return c, st, m, t.TempDir()
}

func bigData(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return b
}

func TestStreamFetchesOnlyRequestedPieces(t *testing.T) {
	data := bigData(10*cs + 123)
	f := &fakeFile{data: data}
	c, st, m, dir := newMedia(t, f, storage.Media{OwnerKind: "post", ChannelID: 1, OwnerID: 5, TGMediaID: 9,
		Kind: "video", FileName: "v.mp4", Mime: "video/mp4", Size: int64(len(data))})

	// A seek near the end: only the last piece is fetched.
	r := httptest.NewRequest("GET", "/m", nil)
	r.Header.Set("Range", "bytes=10485800-")
	w := httptest.NewRecorder()
	c.Serve(w, r, telegram.Channel{ID: 1}, dir, m)
	if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), data[10485800:]) {
		t.Fatalf("code %d, %d bytes", w.Code, w.Body.Len())
	}
	if len(f.got) != 1 || f.got[0] != 10*cs {
		t.Errorf("fetched offsets %v, want only the last piece", f.got)
	}
	if got := w.Header().Get("Content-Range"); got != "bytes 10485800-10485882/10485883" {
		t.Errorf("Content-Range %q", got)
	}

	// The same range again comes from disk.
	w = httptest.NewRecorder()
	c.Serve(w, r, telegram.Channel{ID: 1}, dir, m)
	if len(f.got) != 1 {
		t.Errorf("cached piece fetched again: %v", f.got)
	}

	// A full read completes the file: it is renamed into cache/ and marked done.
	w = httptest.NewRecorder()
	c.Serve(w, httptest.NewRequest("GET", "/m", nil), telegram.Channel{ID: 1}, dir, m)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), data) {
		t.Fatalf("full read: code %d, %d bytes", w.Code, w.Body.Len())
	}
	if len(f.got) != 11 {
		t.Errorf("fetched %d pieces, want 11", len(f.got))
	}
	m, _ = st.MediaByID(context.Background(), m.ID)
	if m.Status != "done" || m.Path != "cache/"+storage.MediaFileName(m) {
		t.Fatalf("media after full read: %+v", m)
	}
	on, err := os.ReadFile(filepath.Join(dir, "cache", storage.MediaFileName(m)))
	if err != nil || !bytes.Equal(on, data) {
		t.Errorf("file on disk: %d bytes, %v", len(on), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cache", storage.MediaFileName(m)+".chunks")); !os.IsNotExist(err) {
		t.Error("chunk map left behind")
	}

	// Done files are served from disk with ranges, without Telegram.
	r = httptest.NewRequest("GET", "/m", nil)
	r.Header.Set("Range", "bytes=0-9")
	w = httptest.NewRecorder()
	c.Serve(w, r, telegram.Channel{ID: 1}, dir, m)
	if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), data[:10]) || len(f.got) != 11 {
		t.Errorf("done file: code %d, fetched %d", w.Code, len(f.got))
	}
}

func TestSmallFileFetchedWhole(t *testing.T) {
	data := bigData(cs + 10) // two pieces, the second short
	f := &fakeFile{data: data}
	c, st, m, dir := newMedia(t, f, storage.Media{OwnerKind: "comment", ChannelID: 1, OwnerID: 7, TGMediaID: 3,
		Kind: "photo", FileName: "p.jpg", Mime: "image/jpeg"})
	w := httptest.NewRecorder()
	c.Serve(w, httptest.NewRequest("GET", "/m", nil), telegram.Channel{ID: 1}, dir, m)
	body, _ := io.ReadAll(w.Body)
	if w.Code != 200 || !bytes.Equal(body, data) || w.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("code %d, %d bytes, type %q", w.Code, len(body), w.Header().Get("Content-Type"))
	}
	if m, _ = st.MediaByID(context.Background(), m.ID); m.Status != "done" {
		t.Errorf("photo not marked done: %+v", m)
	}
}

func TestParseRange(t *testing.T) {
	cases := []struct {
		h          string
		start, end int64
		partial    bool
		ok         bool
	}{
		{"", 0, 99, false, true},
		{"bytes=10-19", 10, 19, true, true},
		{"bytes=90-", 90, 99, true, true},
		{"bytes=95-500", 95, 99, true, true},
		{"bytes=-5", 95, 99, true, true},
		{"bytes=100-", 0, 0, false, false},
		{"bytes=20-10", 0, 0, false, false},
		{"bytes=0-1,5-6", 0, 99, false, true},
	}
	for _, c := range cases {
		s, e, p, ok := parseRange(c.h, 100)
		if s != c.start || e != c.end || p != c.partial || ok != c.ok {
			t.Errorf("%q: got %d-%d %v %v", c.h, s, e, p, ok)
		}
	}
}
