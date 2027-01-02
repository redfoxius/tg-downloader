package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"time"

	"github.com/redfoxius/tg-downloader/internal/export"
	"github.com/redfoxius/tg-downloader/internal/reader"
	"github.com/redfoxius/tg-downloader/internal/storage"
	"github.com/redfoxius/tg-downloader/internal/telegram"
)

const feedPage = 20

type mediaView struct {
	Kind, Src, Name, Size string
	Live                  bool // protected: streamed from Telegram, never saved
}

type postView struct {
	ID        int64
	Date      string
	Text      template.HTML
	Media     []mediaView
	Replies   int
	Protected bool // the post has content protection
	Hidden    bool // protected and nothing readable is cached (e.g. archived before, or offline)
}

type commentView struct {
	ID        int64
	Author    string
	Username  string
	Date      string
	Text      template.HTML
	Media     []mediaView
	Protected bool
	Hidden    bool
	Children  []*commentView
}

type feedView struct {
	Channel telegram.Channel
	Posts   []postView
	Older   int64 // "before" for the next page; 0 = no more cached posts
	Notice  string
}

type postPageView struct {
	Channel  telegram.Channel
	Post     postView
	Comments []*commentView
	Count    int
	Notice   string
}

// unavailable is a Chunker for when Telegram is not connected.
type unavailable struct{}

func (unavailable) Chunk(context.Context, int64) ([]byte, error) {
	return nil, errors.New("not connected to Telegram: this file is not cached yet")
}

func (s *Server) mediaOpener() reader.Opener {
	return reader.OpenerFunc(func(ref telegram.MediaRef) reader.Chunker {
		api, ok := s.tg.API()
		if !ok {
			return unavailable{}
		}
		return telegram.Source{API: api}.Open(ref)
	})
}

// readThrough runs fn against Telegram with a timeout and turns problems into a notice for the page:
// the page is always rendered from the cache.
func (s *Server) readThrough(r *http.Request, fn func(ctx context.Context, rd *reader.Reader) (reader.Refresh, error)) (reader.Refresh, string) {
	api, ok := s.tg.API()
	if !ok {
		return reader.Refresh{}, "Offline: showing what is cached."
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	rd := &reader.Reader{Src: telegram.Source{API: api}, Store: s.store}
	if b := s.sealBox(); b != nil {
		rd.Box = b
	}
	res, err := fn(ctx, rd)
	if err != nil {
		return res, "Could not reach Telegram, showing what is cached: " + err.Error()
	}
	return res, ""
}

func (s *Server) feed(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.channel(w, r)
	if !ok {
		return
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	_, notice := s.readThrough(r, func(ctx context.Context, rd *reader.Reader) (reader.Refresh, error) {
		return rd.RefreshFeed(ctx, ch, int(before), feedPage)
	})
	posts, err := s.store.FeedPosts(r.Context(), ch.ID, before, feedPage)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	views, err := s.postViews(r.Context(), ch.ID, posts)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	v := feedView{Channel: ch, Posts: views, Notice: notice}
	if len(posts) == feedPage {
		v.Older = posts[len(posts)-1].ID
	}
	render(w, "feed.html", v)
}

// postViews renders posts newest first; album parts (same grouped_id, next to each other) are
// merged into one entry.
func (s *Server) postViews(ctx context.Context, channelID int64, posts []storage.Post) ([]postView, error) {
	ids := make([]int64, len(posts))
	for i, p := range posts {
		ids[i] = p.ID
	}
	media, err := s.mediaViews(ctx, channelID, "post", ids)
	if err != nil {
		return nil, err
	}
	var out []postView
	var group int64 // grouped_id of the last entry, 0 if it is not an album
	for _, p := range posts {
		v := postView{ID: p.ID, Date: time.Unix(p.Date, 0).Format("2006-01-02 15:04"), Replies: p.RepliesCount, Protected: p.Protected}
		if !p.Protected {
			v.Text, v.Media = export.RenderText(p.Text, p.Entities), media[p.ID]
		} else if sealed, ok := s.unseal(p.Sealed); ok {
			var t string
			t, v.Media = s.sealedView(channelID, "post", p.ID, sealed)
			v.Text = template.HTML(t) // rendered by export.RenderText: escaped
		} else {
			v.Hidden = true
		}
		if p.GroupedID != 0 && p.GroupedID == group {
			prev := &out[len(out)-1]
			prev.Media = append(v.Media, prev.Media...) // older parts first
			if v.Text != "" {
				prev.Text = v.Text + prev.Text
			}
			prev.Replies = max(prev.Replies, v.Replies)
			prev.Protected = prev.Protected || v.Protected
			prev.Hidden = prev.Hidden && v.Hidden
			prev.ID, prev.Date = p.ID, v.Date // the album opens at its first part, which holds the comments
			continue
		}
		out = append(out, v)
		group = p.GroupedID
	}
	return out, nil
}

func (s *Server) mediaViews(ctx context.Context, channelID int64, kind string, ids []int64) (map[int64][]mediaView, error) {
	list, err := s.store.OwnerMedia(ctx, channelID, kind, ids)
	if err != nil {
		return nil, err
	}
	out := map[int64][]mediaView{}
	for _, m := range list {
		out[m.OwnerID] = append(out[m.OwnerID], mediaView{
			Kind: m.Kind, Name: m.FileName, Size: humanSize(m.Size),
			Src: fmt.Sprintf("/channel/%d/media/%d", channelID, m.ID),
		})
	}
	return out, nil
}

func (s *Server) postPage(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.channel(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("post"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	p, err := s.store.PostByID(r.Context(), ch.ID, id)
	if errors.Is(err, storage.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var notice string
	if ch.HasDiscussion {
		var res reader.Refresh
		res, notice = s.readThrough(r, func(ctx context.Context, rd *reader.Reader) (reader.Refresh, error) {
			return rd.RefreshThread(ctx, ch, id)
		})
		if notice == "" && res.Skipped > 0 {
			notice = fmt.Sprintf("%d protected comments could not be shown: the local key for protected content is unavailable.", res.Skipped)
		}
	}
	views, err := s.postViews(r.Context(), ch.ID, []storage.Post{p})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	rows, err := s.store.PostComments(r.Context(), ch.ID, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	ids := make([]int64, len(rows))
	for i, c := range rows {
		ids[i] = c.ID
	}
	media, err := s.mediaViews(r.Context(), ch.ID, "comment", ids)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	render(w, "post.html", postPageView{Channel: ch, Post: views[0], Comments: s.commentTree(rows, media), Count: len(rows), Notice: notice})
}

// commentTree nests comments by reply_to; replies whose parent is missing become top-level.
func (s *Server) commentTree(rows []storage.CommentRow, media map[int64][]mediaView) []*commentView {
	nodes := make(map[int64]*commentView, len(rows))
	for _, c := range rows {
		name := c.AuthorName
		if name == "" {
			name = c.AuthorUsername
		}
		if name == "" {
			name = "Unknown"
		}
		text, files, hidden := s.commentContent(c, media)
		nodes[c.ID] = &commentView{ID: c.ID, Author: name, Username: c.AuthorUsername,
			Date: time.Unix(c.Date, 0).Format("2006-01-02 15:04"), Text: template.HTML(text), Media: files, // text is escaped by export.RenderText
			Protected: c.Protected, Hidden: hidden}
	}
	var roots []*commentView
	for _, c := range rows {
		if parent, ok := nodes[c.ReplyToID]; ok && c.ReplyToID != c.ID {
			parent.Children = append(parent.Children, nodes[c.ID])
		} else {
			roots = append(roots, nodes[c.ID])
		}
	}
	return roots
}

// serveMedia streams a file of this channel, fetching and caching it on first view.
func (s *Server) serveMedia(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.channel(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("mid"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	m, err := s.store.MediaByID(r.Context(), id)
	if err != nil || m.ChannelID != ch.ID {
		http.NotFound(w, r)
		return
	}
	if p, err := s.store.PostByID(r.Context(), ch.ID, m.PostID); err != nil || p.Protected {
		http.NotFound(w, r) // files of protected posts are never served from the cache
		return
	}
	s.media.Serve(w, r, ch, storage.ChannelDir(s.cfg.DataDir, ch.ID, ch.Username), m)
	s.enforceCacheLimit(context.WithoutCancel(r.Context()), ch)
}

func render(w http.ResponseWriter, name string, v any) {
	if err := tpl.ExecuteTemplate(w, name, v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n > 0:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return ""
}
