package seal

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadCreatesKeyAndRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "cache.key")
	b, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 || st.Size() != keySize {
		t.Fatalf("key file: %v %v", st, err)
	}
	blob := b.Seal([]byte("lesson text"))
	if bytes.Contains(blob, []byte("lesson")) {
		t.Error("plain text visible in the sealed blob")
	}
	again, _ := Load(path) // the same key is reused
	if got, err := again.Open(blob); err != nil || string(got) != "lesson text" {
		t.Fatalf("open: %q %v", got, err)
	}
	os.Remove(path)
	fresh, _ := Load(path) // a new key cannot open the old cache
	if _, err := fresh.Open(blob); err != ErrOpen {
		t.Errorf("old blob opened with a new key: %v", err)
	}
	if _, err := fresh.Open([]byte{1, 2}); err != ErrOpen {
		t.Errorf("short blob: %v", err)
	}
}
