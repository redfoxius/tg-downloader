package web

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/redfoxius/tg-downloader/internal/config"
	"github.com/redfoxius/tg-downloader/internal/reader"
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
	cfg := &config.Config{DataDir: t.TempDir(), SessionPath: filepath.Join(t.TempDir(), "session.json")}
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
		!strings.Contains(body, "Offline") || !strings.Contains(body, "This post is protected") {
		t.Fatalf("feed %d:\n%s", w.Code, body)
	}
	if strings.Index(body, "This post is protected") > strings.Index(body, "Lesson") {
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

func TestProtectedPostShownFromSealedCache(t *testing.T) {
	ctx := context.Background()
	s, st := offlineServer(t, telegram.Channel{ID: 1, Title: "W", NoForwards: true, HasDiscussion: true})
	box := s.sealBox()
	if box == nil {
		t.Fatal("no key")
	}
	seal := func(text string, media ...telegram.Media) []byte {
		b, _ := json.Marshal(reader.Sealed{Text: text, Entities: "[]", Media: media})
		return box.Seal(b)
	}
	video := telegram.Media{TGID: 9, Kind: "video", FileName: "lesson.mp4", Mime: "video/mp4", Size: 5 << 20}
	_ = st.UpsertPost(ctx, storage.Post{ChannelID: 1, ID: 1, Date: 1000, Protected: true, RepliesCount: 1,
		Sealed: seal("Protected <lesson>", video)})
	_ = st.UpsertComment(ctx, storage.Comment{ChannelID: 1, ID: 100, PostID: 1, Date: 1100, Protected: true,
		Sealed: seal("sealed question")})

	body := get(t, s, "/channel/1").Body.String()
	if !strings.Contains(body, "Protected &lt;lesson&gt;") || !strings.Contains(body, `/channel/1/live/post/1/9`) ||
		!strings.Contains(body, `controlslist="nodownload"`) {
		t.Fatalf("feed:\n%s", body)
	}
	if strings.Contains(body, "/channel/1/media/") {
		t.Error("a protected file is linked through the disk cache")
	}
	body = get(t, s, "/channel/1/post/1").Body.String()
	if !strings.Contains(body, "sealed question") {
		t.Fatalf("post:\n%s", body)
	}
	// Plain columns hold nothing of it, so the Archive job and the site cannot leak it.
	if posts, _ := st.ListPosts(ctx, 1); posts[0].Text != "" {
		t.Errorf("plain text stored: %q", posts[0].Text)
	}
	if cs, _ := st.ListComments(ctx, 1); len(cs) != 0 {
		t.Errorf("protected comment visible to the export: %+v", cs)
	}
	// Offline the file cannot be streamed; unknown files and open posts are refused on this route.
	if w := get(t, s, "/channel/1/live/post/1/9"); w.Code != 502 {
		t.Errorf("offline live file: %d", w.Code)
	}
	if w := get(t, s, "/channel/1/live/post/1/8"); w.Code != 404 {
		t.Errorf("unknown live file: %d", w.Code)
	}

	// Logout forgets the key and the sealed copies.
	s.forgetProtected(ctx)
	if p, _ := st.PostByID(ctx, 1, 1); len(p.Sealed) != 0 {
		t.Error("sealed copy kept after logout")
	}
	if body := get(t, s, "/channel/1").Body.String(); !strings.Contains(body, "This post is protected") {
		t.Errorf("after logout:\n%s", body)
	}
}
