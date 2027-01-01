package reader

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/redfoxius/tg-downloader/internal/telegram"
)

func TestStreamKeepsNothingOnDisk(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir) // anything written to a relative path would show up here
	data := bigData(6*cs + 7)
	f := &fakeFile{data: data}
	s := &Stream{Src: OpenerFunc(func(telegram.MediaRef) Chunker { return f }), MaxBytes: 3 * cs}
	ref := telegram.MediaRef{Channel: telegram.Channel{ID: 1}, OwnerKind: "post", OwnerID: 5, PostID: 5, TGMediaID: 9}
	m := telegram.Media{TGID: 9, Kind: "video", Mime: "video/mp4", Size: int64(len(data))}

	r := httptest.NewRequest("GET", "/live", nil)
	r.Header.Set("Range", "bytes=0-")
	w := httptest.NewRecorder()
	s.Serve(w, r, ref, m)
	if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), data) {
		t.Fatalf("code %d, %d bytes", w.Code, w.Body.Len())
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Disposition") != "inline" {
		t.Errorf("headers %v", w.Header())
	}
	if s.MemoryUsed() > 3*cs {
		t.Errorf("memory cache over its limit: %d", s.MemoryUsed())
	}
	// The last pieces are still in memory: reading the end again does not reach Telegram.
	fetched := len(f.got)
	r.Header.Set("Range", "bytes=6291456-")
	w = httptest.NewRecorder()
	s.Serve(w, r, ref, m)
	if !bytes.Equal(w.Body.Bytes(), data[6*cs:]) || len(f.got) != fetched {
		t.Errorf("tail: %d bytes, fetched %d more", w.Body.Len(), len(f.got)-fetched)
	}
	var files []string
	_ = filepath.Walk(dir, func(p string, _ os.FileInfo, _ error) error {
		if p != dir {
			files = append(files, p)
		}
		return nil
	})
	if len(files) != 0 {
		t.Errorf("files written: %v", files)
	}
}

func TestStreamPhotoInMemory(t *testing.T) {
	data := bigData(1000)
	f := &fakeFile{data: data}
	s := &Stream{Src: OpenerFunc(func(telegram.MediaRef) Chunker { return f })}
	ref := telegram.MediaRef{OwnerKind: "comment", OwnerID: 7, PostID: 5, TGMediaID: 3}
	for range 2 {
		w := httptest.NewRecorder()
		s.Serve(w, httptest.NewRequest("GET", "/live", nil), ref, telegram.Media{TGID: 3, Kind: "photo", Mime: "image/jpeg"})
		if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), data) {
			t.Fatalf("code %d", w.Code)
		}
	}
	if len(f.got) != 1 {
		t.Errorf("photo fetched %d times, want once", len(f.got))
	}
}
