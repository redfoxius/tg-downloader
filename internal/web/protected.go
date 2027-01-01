package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/redfoxius/tg-downloader/internal/export"
	"github.com/redfoxius/tg-downloader/internal/reader"
	"github.com/redfoxius/tg-downloader/internal/seal"
	"github.com/redfoxius/tg-downloader/internal/storage"
	"github.com/redfoxius/tg-downloader/internal/telegram"
)

// keyPath is where the key for the protected-content cache lives: next to the session.
func (s *Server) keyPath() string {
	return filepath.Join(filepath.Dir(s.cfg.SessionPath), "cache.key")
}

// sealBox returns the key for protected content, loading or creating it on first use; nil if
// it cannot be loaded (protected posts are then shown as anchors only).
func (s *Server) sealBox() *seal.Box {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.box == nil {
		b, err := seal.Load(s.keyPath())
		if err != nil {
			log.Printf("protected cache disabled: %v", err)
			return nil
		}
		s.box = b
	}
	return s.box
}

// forgetProtected deletes the key and every sealed copy (after logout: the next account gets a
// new key and the old cache becomes unreadable anyway).
func (s *Server) forgetProtected(ctx context.Context) {
	s.mu.Lock()
	s.box = nil
	s.mu.Unlock()
	if err := os.Remove(s.keyPath()); err != nil && !os.IsNotExist(err) {
		log.Printf("remove cache key: %v", err)
	}
	if err := s.store.ClearSealed(ctx); err != nil {
		log.Printf("clear protected cache: %v", err)
	}
}

// unseal opens a sealed post or comment; ok is false when there is nothing readable.
func (s *Server) unseal(blob []byte) (reader.Sealed, bool) {
	var v reader.Sealed
	if len(blob) == 0 {
		return v, false
	}
	b := s.sealBox()
	if b == nil {
		return v, false
	}
	plain, err := b.Open(blob)
	if err != nil || json.Unmarshal(plain, &v) != nil {
		return v, false
	}
	return v, true
}

// sealedView renders sealed content; files point at the live (streamed) route.
func (s *Server) sealedView(channelID int64, ownerKind string, ownerID int64, v reader.Sealed) (textHTML string, media []mediaView) {
	for _, m := range v.Media {
		media = append(media, mediaView{
			Kind: m.Kind, Name: m.FileName, Size: humanSize(m.Size), Live: true,
			Src: fmt.Sprintf("/channel/%d/live/%s/%d/%d", channelID, ownerKind, ownerID, m.TGID),
		})
	}
	return string(export.RenderText(v.Text, v.Entities)), media
}

// serveLive streams a file of a protected post or comment straight from Telegram; nothing is
// written to disk.
func (s *Server) serveLive(w http.ResponseWriter, r *http.Request) {
	ch, ok := s.channel(w, r)
	if !ok {
		return
	}
	kind := r.PathValue("kind")
	owner, err1 := strconv.ParseInt(r.PathValue("owner"), 10, 64)
	tgid, err2 := strconv.ParseInt(r.PathValue("tgid"), 10, 64)
	if err1 != nil || err2 != nil {
		http.NotFound(w, r)
		return
	}
	var blob []byte
	postID := owner
	switch kind {
	case "post":
		p, err := s.store.PostByID(r.Context(), ch.ID, owner)
		if err != nil || !p.Protected {
			http.NotFound(w, r)
			return
		}
		blob = p.Sealed
	case "comment":
		c, err := s.store.CommentByID(r.Context(), ch.ID, owner)
		if err != nil || !c.Protected {
			http.NotFound(w, r)
			return
		}
		blob, postID = c.Sealed, c.PostID
	default:
		http.NotFound(w, r)
		return
	}
	v, ok := s.unseal(blob)
	if !ok {
		http.NotFound(w, r)
		return
	}
	for _, m := range v.Media {
		if m.TGID == tgid {
			ref := telegram.MediaRef{Channel: ch, OwnerKind: kind, OwnerID: owner, PostID: postID, TGMediaID: tgid}
			s.stream.Serve(w, r, ref, m)
			return
		}
	}
	http.NotFound(w, r)
}

// commentContent returns the text and files of a stored comment, opening it when protected.
func (s *Server) commentContent(c storage.CommentRow, media map[int64][]mediaView) (text string, files []mediaView, hidden bool) {
	if !c.Protected {
		return string(export.RenderText(c.Text, c.Entities)), media[c.ID], false
	}
	v, ok := s.unseal(c.Sealed)
	if !ok {
		return "", nil, true
	}
	t, m := s.sealedView(c.ChannelID, "comment", c.ID, v)
	return t, m, false
}
