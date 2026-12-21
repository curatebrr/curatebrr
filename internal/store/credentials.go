// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Keep the encryption key separate from database backups, as qui keeps its
// credential key outside the database. Publish a complete key atomically so
// simultaneous startup cannot read a partially written key or replace one.
func credentialCipher(path string, hasCredentials bool) (cipher.AEAD, error) {
	keyPath := path + ".key"
	key, err := os.ReadFile(keyPath)
	if errors.Is(err, os.ErrNotExist) && !hasCredentials {
		file, createErr := os.CreateTemp(filepath.Dir(keyPath), ".credential-key-*")
		if createErr != nil {
			return nil, createErr
		}
		defer func() { _ = os.Remove(file.Name()) }()
		key = make([]byte, 32)
		_, randomErr := io.ReadFull(rand.Reader, key)
		if randomErr != nil {
			return nil, errors.Join(randomErr, file.Close())
		}
		_, writeErr := file.Write(key)
		syncErr := file.Sync()
		if err := errors.Join(writeErr, syncErr, file.Close()); err != nil {
			return nil, err
		}
		if linkErr := os.Link(file.Name(), keyPath); linkErr != nil && !errors.Is(linkErr, os.ErrExist) {
			return nil, linkErr
		}
		key, err = os.ReadFile(keyPath)
	}
	if err != nil {
		return nil, errors.New("connection encryption key unavailable; restore the database key file")
	}
	if len(key) != 32 {
		return nil, errors.New("invalid connection encryption key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	// AES-GCM with a fresh random nonce, following qui's credential cipher.
	return cipher.NewGCMWithRandomNonce(block)
}
