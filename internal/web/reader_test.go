package web

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/redfoxius/tg-downloader/internal/config"
	"github.com/redfoxius/tg-downloader/internal/storage"
	"github.com/redfoxius/tg-downloader/internal/telegram"
)

// offlineServer has a cached channel list and no Telegram connection: pages render from SQLite.
func offlineServer(t *testing.T, ch telegram.Channel) (*Server, *storage.Store) {
	t.Helper()
	st, err := storage.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg := &config.Config{DataDir: t.TempDir()}
	s := newServer(ctx, telegram.New(telegram.ModeQR, "unused", 1, "h", 5), cfg, "unused", st)
	s.channels = []telegram.Channel{ch}
	return s, st
}

func get(t *testing.T, s *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	r.Host = "127.0.0.1:8181"
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	return w
}

func TestFeedAndPostFromCache(t *testing.T) {
	ctx := context.Background()
	s, st := offlineServer(t, telegram.Channel{ID: 1, Title: "Workshop", HasDiscussion: true})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.UpsertPost(ctx, storage.Post{ChannelID: 1, ID: 1, Date: 1000, Text: "Lesson <one>", RepliesCount: 1}))
	must(st.UpsertPost(ctx, storage.Post{ChannelID: 1, ID: 2, Date: 2000, Protected: true}))
	must(st.AddMedia(ctx, storage.Media{OwnerKind: "post", ChannelID: 1, OwnerID: 1, TGMediaID: 9, Kind: "video", FileName: "v.mp4", Size: 5}))
	must(st.UpsertComment(ctx, storage.Comment{ChannelID: 1, ID: 100, PostID: 1, Date: 1100, Text: "question?"}))
	must(st.UpsertComment(ctx, storage.Comment{ChannelID: 1, ID: 101, PostID: 1, Date: 1200, Text: "answer", ReplyToID: 100}))

	w := get(t, s, "/channel/1")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "Lesson &lt;one&gt;") || !strings.Contains(body, "/channel/1/media/") ||
		!strings.Contains(body, "Offline") || !strings.Contains(body, "protected by its channel") {
		t.Fatalf("feed %d:\n%s", w.Code, body)
	}
	if strings.Index(body, "protected by its channel") > strings.Index(body, "Lesson") {
		t.Error("feed must be newest first")
	}

	w = get(t, s, "/channel/1/post/1")
	body = w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "Comments (2)") || !strings.Contains(body, `<ul class="thread"><li><div class="comment" id="c101">`) {
		t.Fatalf("post %d:\n%s", w.Code, body)
	}
	if w := get(t, s, "/channel/1/post/42"); w.Code != 404 {
		t.Errorf("missing post: %d", w.Code)
	}
}

func TestMediaOfProtectedPostNotServed(t *testing.T) {
	ctx := context.Background()
	s, st := offlineServer(t, telegram.Channel{ID: 1, Title: "W"})
	_ = st.UpsertPost(ctx, storage.Post{ChannelID: 1, ID: 1, Date: 1, Text: "x"})
	_ = st.AddMedia(ctx, storage.Media{OwnerKind: "post", ChannelID: 1, OwnerID: 1, TGMediaID: 9, Kind: "video", FileName: "v.mp4", Size: 5})
	_ = st.UpsertPost(ctx, storage.Post{ChannelID: 1, ID: 1, Date: 1, Protected: true}) // protection turned on later
	list, _ := st.OwnerMedia(ctx, 1, "post", []int64{1})
	if len(list) != 1 {
		t.Fatalf("media %+v", list)
	}
	if w := get(t, s, "/channel/1/media/"+strconv.FormatInt(list[0].ID, 10)); w.Code != 404 {
		t.Errorf("protected post file served: %d", w.Code)
	}
	if w := get(t, s, "/channel/2/media/"+strconv.FormatInt(list[0].ID, 10)); w.Code != 404 {
		t.Errorf("file served under another channel: %d", w.Code)
	}
}
