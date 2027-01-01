package reader

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/redfoxius/tg-downloader/internal/storage"
	"github.com/redfoxius/tg-downloader/internal/telegram"
)

type fakeSrc struct {
	posts    []telegram.Post
	comments []telegram.Comment
	gotMin   int
}

func (f *fakeSrc) FetchPage(_ context.Context, _ telegram.Channel, _, _ int) ([]telegram.Post, int, error) {
	return f.posts, 0, nil
}

func (f *fakeSrc) FetchComments(_ context.Context, _ telegram.Channel, _, minID int, fn func(telegram.Comment) error) error {
	f.gotMin = minID
	for _, c := range f.comments {
		if c.ID > minID {
			if err := fn(c); err != nil {
				return err
			}
		}
	}
	return nil
}

func TestRefreshStoresOpenAndAnchorsProtected(t *testing.T) {
	ctx := context.Background()
	st, err := storage.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	src := &fakeSrc{
		posts: []telegram.Post{
			{ID: 2, Date: time.Unix(20, 0), Text: "secret", Protected: true, RepliesCount: 1,
				Media: []telegram.Media{{TGID: 22, Kind: "video", FileName: "s.mp4"}}},
			{ID: 1, Date: time.Unix(10, 0), Text: "open", Media: []telegram.Media{{TGID: 11, Kind: "video", FileName: "o.mp4"}}},
		},
		comments: []telegram.Comment{
			{ID: 101, Date: time.Unix(30, 0), Text: "hidden", Protected: true},
			{ID: 100, Date: time.Unix(25, 0), Text: "visible", Author: &telegram.User{ID: 5, Name: "Ann"}},
		},
	}
	rd := &Reader{Src: src, Store: st}
	ch := telegram.Channel{ID: 1, Title: "W"}
	if _, err := rd.RefreshFeed(ctx, ch, 0, 20); err != nil {
		t.Fatal(err)
	}
	feed, _ := st.FeedPosts(ctx, 1, 0, 20)
	if len(feed) != 2 || feed[0].ID != 2 || !feed[0].Protected || feed[0].Text != "" || feed[1].Text != "open" {
		t.Fatalf("feed = %+v", feed)
	}
	if m, _ := st.OwnerMedia(ctx, 1, "post", []int64{1, 2}); len(m) != 1 || m[0].OwnerID != 1 {
		t.Errorf("media = %+v, want only the open post's file", m)
	}
	res, err := rd.RefreshThread(ctx, ch, 2)
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := st.PostComments(ctx, 1, 2)
	if res.Skipped != 1 || len(cs) != 1 || cs[0].Text != "visible" || cs[0].AuthorName != "Ann" {
		t.Errorf("skipped %d, comments %+v", res.Skipped, cs)
	}
	if _, err := rd.RefreshThread(ctx, ch, 2); err != nil || src.gotMin != 100 {
		t.Errorf("second refresh must start after the stored comment: min %d, %v", src.gotMin, err)
	}
}

type plainBox struct{}

func (plainBox) Seal(b []byte) []byte { return append([]byte("sealed:"), b...) }

func TestRefreshSealsProtectedContent(t *testing.T) {
	ctx := context.Background()
	st, err := storage.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	src := &fakeSrc{
		posts: []telegram.Post{{ID: 2, Date: time.Unix(20, 0), Text: "secret", Protected: true,
			Media: []telegram.Media{{TGID: 22, Kind: "video", FileName: "s.mp4"}}}},
		comments: []telegram.Comment{{ID: 101, Date: time.Unix(30, 0), Text: "hidden", Protected: true,
			Media: []telegram.Media{{TGID: 33, Kind: "photo"}}}},
	}
	rd := &Reader{Src: src, Store: st, Box: plainBox{}}
	ch := telegram.Channel{ID: 1}
	if _, err := rd.RefreshFeed(ctx, ch, 0, 20); err != nil {
		t.Fatal(err)
	}
	p, _ := st.PostByID(ctx, 1, 2)
	if p.Text != "" || !strings.HasPrefix(string(p.Sealed), "sealed:") || !strings.Contains(string(p.Sealed), "s.mp4") {
		t.Errorf("post = %+v", p)
	}
	if res, err := rd.RefreshThread(ctx, ch, 2); err != nil || res.Skipped != 0 {
		t.Fatalf("thread: %+v %v", res, err)
	}
	c, _ := st.CommentByID(ctx, 1, 101)
	if !c.Protected || c.Text != "" || !strings.Contains(string(c.Sealed), "hidden") {
		t.Errorf("comment = %+v", c)
	}
	for _, kind := range []string{"post", "comment"} {
		if m, _ := st.OwnerMedia(ctx, 1, kind, []int64{2, 101}); len(m) != 0 {
			t.Errorf("file rows for protected %s: %+v", kind, m)
		}
	}
}
