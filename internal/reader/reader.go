// Package reader backs the in-app client: it refreshes the local cache from Telegram on demand
// (read-through) and serves media, fetching it on first view.
package reader

import (
	"context"
	"time"

	"github.com/redfoxius/tg-downloader/internal/storage"
	"github.com/redfoxius/tg-downloader/internal/telegram"
)

// Source is what the reader needs from Telegram; satisfied by telegram.Source.
type Source interface {
	FetchPage(ctx context.Context, ch telegram.Channel, offsetID, limit int) ([]telegram.Post, int, error)
	FetchComments(ctx context.Context, ch telegram.Channel, postID, minID int, fn func(telegram.Comment) error) error
}

type Reader struct {
	Src   Source
	Store *storage.Store
}

// Refresh reports what a refresh did; Skipped counts protected comments that were not stored.
type Refresh struct {
	Next    int // offset of the next (older) page in Telegram; 0 = end of history
	Skipped int
}

// RefreshFeed fetches one page of the channel from Telegram and stores it. Every file of a stored
// post is registered (pending), so it can be opened in the client. A protected post (by the
// channel or by itself) is stored only as an anchor for its comments: no text, no files.
func (r *Reader) RefreshFeed(ctx context.Context, ch telegram.Channel, offsetID, limit int) (Refresh, error) {
	var res Refresh
	if err := r.Store.UpsertChannel(ctx, storage.Channel{
		ID: ch.ID, AccessHash: ch.AccessHash, Title: ch.Title, Username: ch.Username, NoForwards: ch.NoForwards,
	}); err != nil {
		return res, err
	}
	posts, next, err := r.Src.FetchPage(ctx, ch, offsetID, limit)
	if err != nil {
		return res, err
	}
	res.Next = next
	for _, p := range posts {
		if ch.NoForwards || p.Protected {
			if err := r.Store.UpsertPost(ctx, storage.Post{
				ChannelID: ch.ID, ID: int64(p.ID), Date: p.Date.Unix(), GroupedID: p.GroupedID,
				RepliesCount: p.RepliesCount, Protected: true,
			}); err != nil {
				return res, err
			}
			continue
		}
		if err := r.Store.UpsertPost(ctx, storage.Post{
			ChannelID: ch.ID, ID: int64(p.ID), Date: p.Date.Unix(), EditDate: unixOrZero(p.EditDate),
			Text: p.Text, Entities: p.EntitiesJSON, GroupedID: p.GroupedID, RepliesCount: p.RepliesCount,
		}); err != nil {
			return res, err
		}
		if err := r.addMedia(ctx, "post", ch.ID, int64(p.ID), p.Media); err != nil {
			return res, err
		}
	}
	return res, nil
}

// RefreshThread fetches comments of the post newer than the stored ones. Protected comments
// (protected discussion group or message) are skipped.
func (r *Reader) RefreshThread(ctx context.Context, ch telegram.Channel, postID int64) (Refresh, error) {
	var res Refresh
	minID, err := r.Store.MaxCommentID(ctx, ch.ID, postID)
	if err != nil {
		return res, err
	}
	n := 0
	err = r.Src.FetchComments(ctx, ch, int(postID), int(minID), func(c telegram.Comment) error {
		if c.Protected {
			res.Skipped++
			return nil
		}
		n++
		var authorID int64
		if c.Author != nil {
			authorID = c.Author.ID
			if err := r.Store.UpsertUser(ctx, storage.User{ID: c.Author.ID, Name: c.Author.Name, Username: c.Author.Username}); err != nil {
				return err
			}
		}
		if err := r.Store.UpsertComment(ctx, storage.Comment{
			ChannelID: ch.ID, ID: int64(c.ID), PostID: postID, AuthorID: authorID, Date: c.Date.Unix(),
			Text: c.Text, Entities: c.EntitiesJSON, ReplyToID: int64(c.ReplyToID),
		}); err != nil {
			return err
		}
		return r.addMedia(ctx, "comment", ch.ID, int64(c.ID), c.Media)
	})
	return res, err
}

func (r *Reader) addMedia(ctx context.Context, kind string, channelID, ownerID int64, list []telegram.Media) error {
	for _, m := range list {
		if err := r.Store.AddMedia(ctx, storage.Media{
			OwnerKind: kind, ChannelID: channelID, OwnerID: ownerID, TGMediaID: m.TGID,
			Kind: m.Kind, FileName: m.FileName, Mime: m.Mime, Size: m.Size, Duration: m.Duration,
		}); err != nil {
			return err
		}
	}
	return nil
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
