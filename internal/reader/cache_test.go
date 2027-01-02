package reader

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/redfoxius/tg-downloader/internal/storage"
)

func TestEvictOldestFirstAndKeepsArchive(t *testing.T) {
	ctx := context.Background()
	st, err := storage.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	write := func(rel string, n int, age time.Duration) {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		_ = os.Chtimes(p, at, at)
	}
	// Three cached files (old, middle, just used) plus a partial one and an archived file.
	for i, name := range []string{"old", "mid"} {
		m := storage.Media{OwnerKind: "post", ChannelID: 1, OwnerID: int64(i + 1), TGMediaID: 9, Kind: "video", FileName: name}
		_ = st.AddMedia(ctx, m)
	}
	list, _ := st.PendingMedia(ctx, 1)
	_ = st.SetMediaDone(ctx, list[0].ID, "cache/old")
	_ = st.SetMediaDone(ctx, list[1].ID, "cache/mid")
	write("cache/old", 100, time.Hour)
	write("cache/mid", 100, 30*time.Minute)
	write("cache/new", 100, 0)
	write("cache/big.part", 50, 10*time.Minute)
	write("cache/big.chunks", 1, 10*time.Minute)
	write("media/archived", 1000, 2*time.Hour)

	u, _ := DiskUsage(dir)
	if u.CacheFiles != 3 || u.CacheBytes != 300 || u.PartialBytes != 51 || u.ArchiveBytes != 1000 {
		t.Fatalf("usage %+v", u)
	}
	freed, err := Evict(ctx, st, 1, dir, 200)
	if err != nil {
		t.Fatal(err)
	}
	// 351 bytes over a 200 limit: the two least recently used files go, the partial one and the
	// file used just now stay.
	if freed != 200 {
		t.Errorf("freed %d", freed)
	}
	for _, gone := range []string{"cache/old", "cache/mid"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("%s kept", gone)
		}
	}
	for _, kept := range []string{"cache/new", "cache/big.part", "cache/big.chunks", "media/archived"} {
		if _, err := os.Stat(filepath.Join(dir, kept)); err != nil {
			t.Errorf("%s removed", kept)
		}
	}
	if m, _ := st.MediaByID(ctx, list[0].ID); m.Status != "pending" || m.Path != "" {
		t.Errorf("evicted file still marked done: %+v", m)
	}

	if err := ClearCache(ctx, st, 1, dir); err != nil {
		t.Fatal(err)
	}
	if u, _ := DiskUsage(dir); u.CacheTotal() != 0 || u.ArchiveBytes != 1000 {
		t.Errorf("after clear %+v", u)
	}
	if m, _ := st.MediaByID(ctx, list[1].ID); m.Status != "pending" {
		t.Errorf("cleared file still marked done: %+v", m)
	}
}
