// Package seal encrypts cached content of protected messages with a local key (AES-256-GCM),
// so it is readable only inside the client. Deleting the key makes the whole cache unreadable.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const keySize = 32

// Box seals and opens blobs with one key.
type Box struct{ aead cipher.AEAD }

// Load reads the key at path, creating a new random one (0600) when there is none.
func Load(path string) (*Box, error) {
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, keySize)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, key, 0o600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if len(key) != keySize {
		return nil, fmt.Errorf("%s: want a %d-byte key, got %d bytes", path, keySize, len(key))
	}
	return New(key)
}

// New builds a Box from a raw key.
func New(key []byte) (*Box, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal returns nonce || ciphertext.
func (b *Box) Seal(plain []byte) []byte {
	nonce := make([]byte, b.aead.NonceSize(), b.aead.NonceSize()+len(plain)+b.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	return b.aead.Seal(nonce, nonce, plain, nil)
}

// ErrOpen means the blob was sealed with another key or is damaged.
var ErrOpen = errors.New("sealed data cannot be opened with this key")

func (b *Box) Open(blob []byte) ([]byte, error) {
	n := b.aead.NonceSize()
	if len(blob) < n {
		return nil, ErrOpen
	}
	out, err := b.aead.Open(nil, blob[:n], blob[n:], nil)
	if err != nil {
		return nil, ErrOpen
	}
	return out, nil
}
