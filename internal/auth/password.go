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

package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	argon2Time    uint32 = 2
	argon2Memory  uint32 = 32 * 1024
	argon2Threads uint8  = 1
	argon2KeyLen  uint32 = 32
	argon2SaltLen        = 16

	panelPasswordMinLen = 8
	panelPasswordMaxLen = 128
	panelPasswordErrMsg = "password must be 8-128 characters and include at least 3 of: uppercase letters, lowercase letters, digits, and special characters"
)

// ValidatePanelPassword enforces Cloudex panel user/admin password format requirements:
// 8-128 characters (runes), non-whitespace-only, no control characters, and at least
// 3 of 4 character classes (uppercase A-Z, lowercase a-z, digit 0-9, special/symbol).
func ValidatePanelPassword(password string) error {
	if strings.TrimSpace(password) == "" {
		return errors.New(panelPasswordErrMsg)
	}
	n := utf8.RuneCountInString(password)
	if n < panelPasswordMinLen || n > panelPasswordMaxLen {
		return errors.New(panelPasswordErrMsg)
	}

	var hasUpper, hasLower, hasDigit, hasSpecial bool
	for _, r := range password {
		switch {
		case unicode.IsControl(r):
			return errors.New(panelPasswordErrMsg)
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		case r >= 'a' && r <= 'z':
			hasLower = true
		case r >= '0' && r <= '9':
			hasDigit = true
		case !unicode.IsSpace(r) && !unicode.IsLetter(r) && !unicode.IsDigit(r) && unicode.IsPrint(r):
			hasSpecial = true
		}
	}

	classes := 0
	if hasUpper {
		classes++
	}
	if hasLower {
		classes++
	}
	if hasDigit {
		classes++
	}
	if hasSpecial {
		classes++
	}
	if classes < 3 {
		return errors.New(panelPasswordErrMsg)
	}
	return nil
}

// HashPassword hashes a plaintext password with Argon2id (t=2, m=32768 KiB, p=1, keyLen=32)
// and returns a PHC-formatted encoded hash string.
func HashPassword(plain string) (string, error) {
	if plain == "" {
		return "", errors.New("auth: password cannot be empty")
	}

	salt := make([]byte, argon2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: generate salt: %w", err)
	}

	hash := argon2.IDKey([]byte(plain), salt, argon2Time, argon2Memory, argon2Threads, argon2KeyLen)
	encodedSalt := base64.RawStdEncoding.EncodeToString(salt)
	encodedHash := base64.RawStdEncoding.EncodeToString(hash)

	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argon2Memory, argon2Time, argon2Threads, encodedSalt, encodedHash,
	), nil
}

// VerifyPassword verifies a plaintext password against a PHC-formatted Argon2id hash string.
func VerifyPassword(plain, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false, errors.New("auth: invalid argon2id hash format")
	}

	version, err := parseKeyValueUint(parts[2], "v")
	if err != nil || version != argon2.Version {
		return false, errors.New("auth: unsupported argon2id version")
	}

	mem, timeCost, threads, err := parseArgon2Params(parts[3])
	if err != nil {
		return false, err
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return false, errors.New("auth: invalid argon2id salt encoding")
	}

	expectedHash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(expectedHash) == 0 {
		return false, errors.New("auth: invalid argon2id digest encoding")
	}

	if plain == "" {
		return false, nil
	}

	derived := argon2.IDKey([]byte(plain), salt, timeCost, mem, threads, uint32(len(expectedHash)))
	return subtle.ConstantTimeCompare(derived, expectedHash) == 1, nil
}

func parseKeyValueUint(segment, expectedKey string) (uint64, error) {
	k, v, ok := strings.Cut(segment, "=")
	if !ok || k != expectedKey || v == "" {
		return 0, fmt.Errorf("auth: invalid parameter %q", segment)
	}
	parsed, err := strconv.ParseUint(v, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("auth: invalid parameter value %q: %w", segment, err)
	}
	return parsed, nil
}

func parseArgon2Params(segment string) (memory, timeCost uint32, threads uint8, err error) {
	fields := strings.Split(segment, ",")
	if len(fields) != 3 {
		return 0, 0, 0, errors.New("auth: invalid argon2id parameters")
	}

	m, err := parseKeyValueUint(fields[0], "m")
	if err != nil || m == 0 {
		return 0, 0, 0, errors.New("auth: invalid argon2id memory parameter")
	}
	t, err := parseKeyValueUint(fields[1], "t")
	if err != nil || t == 0 {
		return 0, 0, 0, errors.New("auth: invalid argon2id time parameter")
	}
	p, err := parseKeyValueUint(fields[2], "p")
	if err != nil || p == 0 || p > 255 {
		return 0, 0, 0, errors.New("auth: invalid argon2id threads parameter")
	}

	return uint32(m), uint32(t), uint8(p), nil
}
