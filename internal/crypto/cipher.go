// Copyright 2026 buffmio
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
)

const keySize = 32

// Cipher wraps AES-256-GCM authenticated encryption and HKDF-SHA256 subkey derivation.
type Cipher struct {
	masterKey []byte
	aead      cipher.AEAD
}

// NewCipher validates a 32-byte master key and constructs a Cipher instance.
func NewCipher(masterKey []byte) (*Cipher, error) {
	if len(masterKey) != keySize {
		return nil, fmt.Errorf("crypto: master key must be %d bytes, got %d", keySize, len(masterKey))
	}

	keyCopy := make([]byte, keySize)
	copy(keyCopy, masterKey)

	block, err := aes.NewCipher(keyCopy)
	if err != nil {
		return nil, fmt.Errorf("crypto: init aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("crypto: init gcm: %w", err)
	}

	return &Cipher{
		masterKey: keyCopy,
		aead:      aead,
	}, nil
}

// Encrypt encrypts plaintext using AES-256-GCM with a random 12-byte nonce prefixed to the ciphertext.
func (c *Cipher) Encrypt(plaintext []byte) ([]byte, error) {
	if c == nil || c.aead == nil {
		return nil, errors.New("crypto: cipher is not initialized")
	}

	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("crypto: generate nonce: %w", err)
	}

	return c.aead.Seal(nonce, nonce, plaintext, nil), nil
}

// Decrypt authenticates and decrypts ciphertext formatted as nonce[12] || gcmSealed.
func (c *Cipher) Decrypt(ciphertext []byte) ([]byte, error) {
	if c == nil || c.aead == nil {
		return nil, errors.New("crypto: cipher is not initialized")
	}

	nonceSize := c.aead.NonceSize()
	if len(ciphertext) < nonceSize+c.aead.Overhead() {
		return nil, errors.New("crypto: ciphertext too short")
	}

	nonce, sealed := ciphertext[:nonceSize], ciphertext[nonceSize:]
	plaintext, err := c.aead.Open(nil, nonce, sealed, nil)
	if err != nil {
		return nil, fmt.Errorf("crypto: decrypt failed: %w", err)
	}
	return plaintext, nil
}

// DeriveSubkey derives a 32-byte purpose-specific subkey via HKDF-SHA256.
func (c *Cipher) DeriveSubkey(info string) []byte {
	if c == nil || len(c.masterKey) != keySize {
		panic("crypto: DeriveSubkey called on uninitialized Cipher")
	}

	reader := hkdf.New(sha256.New, c.masterKey, nil, []byte(info))
	subkey := make([]byte, keySize)
	if _, err := io.ReadFull(reader, subkey); err != nil {
		panic(fmt.Sprintf("crypto: hkdf read failed: %v", err))
	}
	return subkey
}

// MaskSecret masks a secret leaving only the first 4 and last 4 characters visible,
// or returns "****" for strings shorter than 8 characters.
func MaskSecret(s string) string {
	runes := []rune(s)
	if len(runes) < 8 {
		return "****"
	}
	return string(runes[:4]) + "****" + string(runes[len(runes)-4:])
}
