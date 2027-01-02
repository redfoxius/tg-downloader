package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// CacheLimitMB is the channel's limit for its reader cache (0 = unlimited).
func (s *Store) CacheLimitMB(ctx context.Context, channelID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT cache_limit_mb FROM channel_settings WHERE channel_id = ?`, channelID).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

// SetCacheLimitMB stores the limit without touching the archive settings.
func (s *Store) SetCacheLimitMB(ctx context.Context, channelID int64, mb int) error {
	d := DefaultSettings()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO channel_settings (channel_id, include_comments, dl_video, dl_document, dl_photo, concurrency, cache_limit_mb)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (channel_id) DO UPDATE SET cache_limit_mb = excluded.cache_limit_mb`,
		channelID, d.IncludeComments, d.DLVideo, d.DLDocument, d.DLPhoto, d.Concurrency, max(mb, 0))
	return err
}

// ForgetCachedFiles marks files whose stored path is one of paths (or, with no paths, every file
// under cache/) as not downloaded, after they were removed from disk. Archived files in media/
// are never touched.
func (s *Store) ForgetCachedFiles(ctx context.Context, channelID int64, paths []string) error {
	if paths == nil {
		_, err := s.db.ExecContext(ctx, `
UPDATE media SET status = 'pending', path = NULL WHERE channel_id = ? AND path LIKE 'cache/%'`, channelID)
		return err
	}
	if len(paths) == 0 {
		return nil
	}
	args := []any{channelID}
	for _, p := range paths {
		args = append(args, p)
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE media SET status = 'pending', path = NULL
WHERE channel_id = ? AND path IN (?`+strings.Repeat(",?", len(paths)-1)+`)`, args...)
	return err
}

// SealedBytes is the size of the channel's encrypted protected-content cache.
func (s *Store) SealedBytes(ctx context.Context, channelID int64) (int64, error) {
	var posts, comments sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT SUM(length(sealed)) FROM posts WHERE channel_id = ?`, channelID).Scan(&posts); err != nil {
		return 0, err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT SUM(length(sealed)) FROM comments WHERE channel_id = ?`, channelID).Scan(&comments); err != nil {
		return 0, err
	}
	return posts.Int64 + comments.Int64, nil
}

// ClearSealedChannel drops the channel's encrypted copies; they come back on the next online view.
func (s *Store) ClearSealedChannel(ctx context.Context, channelID int64) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE posts SET sealed = NULL WHERE channel_id = ? AND sealed IS NOT NULL`, channelID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM comments WHERE channel_id = ? AND protected = 1`, channelID)
	return err
}

// KnownChannels lists the channels stored in the archive (seen by the reader or the Archive job).
func (s *Store) KnownChannels(ctx context.Context) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, access_hash, title, username, COALESCE(discussion_id, 0), noforwards FROM channels ORDER BY title`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Channel
	for rows.Next() {
		var c Channel
		if err := rows.Scan(&c.ID, &c.AccessHash, &c.Title, &c.Username, &c.DiscussionID, &c.NoForwards); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
