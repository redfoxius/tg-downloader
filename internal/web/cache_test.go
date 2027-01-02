package web

import (
	"context"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/redfoxius/tg-downloader/internal/storage"
	"github.com/redfoxius/tg-downloader/internal/telegram"
)

func post(t *testing.T, s *Server, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	r.Host = "127.0.0.1:8181"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	return w
}

func TestChannelCachePage(t *testing.T) {
	ctx := context.Background()
	ch := telegram.Channel{ID: 1, Title: "W", Username: "w"}
	s, st := offlineServer(t, ch)
	_ = st.UpsertChannel(ctx, storage.Channel{ID: 1, Title: "W", Username: "w"})
	dir := storage.ChannelDir(s.cfg.DataDir, 1, "w")
	_ = os.MkdirAll(filepath.Join(dir, "cache"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "media"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "cache", "a"), make([]byte, 3<<20), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "media", "kept"), make([]byte, 10), 0o644)
	_ = st.UpsertPost(ctx, storage.Post{ChannelID: 1, ID: 1, Date: 1, Protected: true, Sealed: make([]byte, 2048)})

	body := get(t, s, "/channel/1/cache").Body.String()
	if !strings.Contains(body, "3.0 MB (1 files)") || !strings.Contains(body, "2 KB") {
		t.Fatalf("cache page:\n%s", body)
	}
	if body := get(t, s, "/cache").Body.String(); !strings.Contains(body, "/channel/1/cache") {
		t.Errorf("overview:\n%s", body)
	}

	if w := post(t, s, "/channel/1/cache/limit", url.Values{"limit_mb": {"-1"}}); !strings.Contains(w.Header().Get("Location"), "whole+number") {
		t.Errorf("bad limit accepted: %v", w.Header())
	}
	post(t, s, "/channel/1/cache/limit", url.Values{"limit_mb": {"50"}})
	if mb, _ := st.CacheLimitMB(ctx, 1); mb != 50 {
		t.Errorf("limit = %d", mb)
	}
	if set, _ := st.Settings(ctx, 1); !set.DLVideo || set.Concurrency != 3 {
		t.Errorf("archive settings changed by the limit: %+v", set)
	}

	post(t, s, "/channel/1/cache/clear-files", nil)
	if _, err := os.Stat(filepath.Join(dir, "cache", "a")); !os.IsNotExist(err) {
		t.Error("cached file kept")
	}
	if _, err := os.Stat(filepath.Join(dir, "media", "kept")); err != nil {
		t.Error("archived file removed")
	}
	post(t, s, "/channel/1/cache/clear-protected", nil)
	if n, _ := st.SealedBytes(ctx, 1); n != 0 {
		t.Errorf("sealed bytes left: %d", n)
	}
	if w := post(t, s, "/channel/1/cache/nope", nil); w.Code != 404 {
		t.Errorf("unknown action: %d", w.Code)
	}
}
