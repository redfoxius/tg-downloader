package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// FeedPosts returns up to limit stored posts with id below beforeID (0 = from the newest),
// newest first.
func (s *Store) FeedPosts(ctx context.Context, channelID, beforeID int64, limit int) ([]Post, error) {
	if beforeID <= 0 {
		beforeID = 1 << 62
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, date, text, entities, COALESCE(grouped_id, 0), replies_count, COALESCE(edit_date, 0), protected, sealed
FROM posts WHERE channel_id = ? AND id < ? ORDER BY id DESC LIMIT ?`, channelID, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Post
	for rows.Next() {
		p := Post{ChannelID: channelID}
		if err := rows.Scan(&p.ID, &p.Date, &p.Text, &p.Entities, &p.GroupedID, &p.RepliesCount, &p.EditDate, &p.Protected, &p.Sealed); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errors.New("not found")

// PostByID returns one stored post.
func (s *Store) PostByID(ctx context.Context, channelID, id int64) (Post, error) {
	p := Post{ChannelID: channelID, ID: id}
	err := s.db.QueryRowContext(ctx, `
SELECT date, text, entities, COALESCE(grouped_id, 0), replies_count, COALESCE(edit_date, 0), protected, sealed
FROM posts WHERE channel_id = ? AND id = ?`, channelID, id).
		Scan(&p.Date, &p.Text, &p.Entities, &p.GroupedID, &p.RepliesCount, &p.EditDate, &p.Protected, &p.Sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// PostComments returns the stored comments of one post, oldest first.
func (s *Store) PostComments(ctx context.Context, channelID, postID int64) ([]CommentRow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT c.id, c.post_id, COALESCE(c.author_id, 0), c.date, c.text, c.entities, COALESCE(c.reply_to_id, 0),
  COALESCE(u.name, ''), COALESCE(u.username, ''), c.protected, c.sealed
FROM comments c LEFT JOIN users u ON u.id = c.author_id
WHERE c.channel_id = ? AND c.post_id = ? ORDER BY c.date, c.id`, channelID, postID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CommentRow
	for rows.Next() {
		r := CommentRow{Comment: Comment{ChannelID: channelID}}
		if err := rows.Scan(&r.ID, &r.PostID, &r.AuthorID, &r.Date, &r.Text, &r.Entities, &r.ReplyToID,
			&r.AuthorName, &r.AuthorUsername, &r.Protected, &r.Sealed); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CommentByID returns one stored comment (without author details).
func (s *Store) CommentByID(ctx context.Context, channelID, id int64) (Comment, error) {
	c := Comment{ChannelID: channelID, ID: id}
	err := s.db.QueryRowContext(ctx, `
SELECT post_id, COALESCE(author_id, 0), date, text, entities, COALESCE(reply_to_id, 0), protected, sealed
FROM comments WHERE channel_id = ? AND id = ?`, channelID, id).
		Scan(&c.PostID, &c.AuthorID, &c.Date, &c.Text, &c.Entities, &c.ReplyToID, &c.Protected, &c.Sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// ClearSealed drops every encrypted copy, e.g. after logout when the key is replaced.
func (s *Store) ClearSealed(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE posts SET sealed = NULL WHERE sealed IS NOT NULL`); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM comments WHERE protected = 1`)
	return err
}

// OwnerMedia returns every known file (any status) of the given posts or comments, in id order.
func (s *Store) OwnerMedia(ctx context.Context, channelID int64, ownerKind string, ownerIDs []int64) ([]Media, error) {
	if len(ownerIDs) == 0 {
		return nil, nil
	}
	args := []any{channelID, ownerKind}
	for _, id := range ownerIDs {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, owner_id, tg_media_id, kind, file_name, mime, size, COALESCE(duration, 0), COALESCE(path, ''), status
FROM media WHERE channel_id = ? AND owner_kind = ? AND owner_id IN (?`+strings.Repeat(",?", len(ownerIDs)-1)+`)
ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Media
	for rows.Next() {
		m := Media{ChannelID: channelID, OwnerKind: ownerKind}
		if err := rows.Scan(&m.ID, &m.OwnerID, &m.TGMediaID, &m.Kind, &m.FileName, &m.Mime, &m.Size, &m.Duration,
			&m.Path, &m.Status); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MediaByID returns one file with the post it belongs to (PostID).
func (s *Store) MediaByID(ctx context.Context, id int64) (Media, error) {
	var m Media
	err := s.db.QueryRowContext(ctx, `
SELECT m.id, m.owner_kind, m.channel_id, m.owner_id, COALESCE(c.post_id, m.owner_id), m.tg_media_id,
  m.kind, m.file_name, m.mime, m.size, COALESCE(m.duration, 0), COALESCE(m.path, ''), m.status
FROM media m LEFT JOIN comments c
  ON m.owner_kind = 'comment' AND c.channel_id = m.channel_id AND c.id = m.owner_id
WHERE m.id = ?`, id).
		Scan(&m.ID, &m.OwnerKind, &m.ChannelID, &m.OwnerID, &m.PostID, &m.TGMediaID, &m.Kind, &m.FileName,
			&m.Mime, &m.Size, &m.Duration, &m.Path, &m.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// MediaFileName is unique per media (ids) and safe on disk (no separators, bounded length).
func MediaFileName(m Media) string {
	base := strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, filepath.Base(m.FileName))
	if ext := filepath.Ext(base); len(base) > 100 {
		base = base[:100-len(ext)] + ext
	}
	return fmt.Sprintf("%s-%d-%d-%s", m.OwnerKind, m.OwnerID, m.TGMediaID, base)
}
