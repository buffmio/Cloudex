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
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/oswald/cloudex/internal/crypto"
)

const (
	// SessionCookieName is the HTTP cookie carrying the signed session JWT.
	SessionCookieName = "cloudex_session"
	// DefaultSessionTTL is the default lifetime of a login session cookie (24 hours).
	DefaultSessionTTL = 24 * time.Hour

	jwtSigningPurpose = "jwt-signing"
	jwtIssuer         = "cloudex"
	minSigningKeyLen  = 32
)

// Role represents a Cloudex RBAC user role.
type Role string

const (
	RoleAdmin    Role = "admin"
	RoleOperator Role = "operator"
	RoleViewer   Role = "viewer"
)

// Valid reports whether the role is one of the supported Cloudex RBAC roles.
func (r Role) Valid() bool {
	switch r {
	case RoleAdmin, RoleOperator, RoleViewer:
		return true
	default:
		return false
	}
}

// ParseRole parses a case-sensitive role name.
func ParseRole(s string) (Role, error) {
	r := Role(strings.TrimSpace(s))
	if !r.Valid() {
		return "", fmt.Errorf("auth: invalid role %q", s)
	}
	return r, nil
}

// Principal represents the authenticated Cloudex user extracted from a session JWT.
type Principal struct {
	UserID      uuid.UUID `json:"user_id"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name"`
	Role        Role      `json:"role"`
}

type tokenClaims struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        Role   `json:"role"`
	jwt.RegisteredClaims
}

// TokenOption configures optional behavior on TokenManager.
type TokenOption func(*TokenManager)

// WithClock overrides the clock used for issuing and validating JWT timestamps.
func WithClock(now func() time.Time) TokenOption {
	return func(tm *TokenManager) {
		if now != nil {
			tm.now = now
		}
	}
}

// TokenManager issues and verifies HS256 JWT session tokens using an HKDF-derived subkey.
type TokenManager struct {
	signingKey []byte
	now        func() time.Time
}

// NewTokenManager derives a dedicated HS256 signing subkey from cipher and constructs a TokenManager.
func NewTokenManager(cipher *crypto.Cipher, opts ...TokenOption) (*TokenManager, error) {
	if cipher == nil {
		return nil, errors.New("auth: cipher cannot be nil")
	}
	return NewTokenManagerWithKey(cipher.DeriveSubkey(jwtSigningPurpose), opts...)
}

// NewTokenManagerWithKey constructs a TokenManager from an explicit >=32-byte HMAC signing key.
func NewTokenManagerWithKey(signingKey []byte, opts ...TokenOption) (*TokenManager, error) {
	if len(signingKey) < minSigningKeyLen {
		return nil, fmt.Errorf("auth: signing key must be at least %d bytes, got %d", minSigningKeyLen, len(signingKey))
	}
	keyCopy := make([]byte, len(signingKey))
	copy(keyCopy, signingKey)

	tm := &TokenManager{
		signingKey: keyCopy,
		now:        time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(tm)
		}
	}
	return tm, nil
}

// Issue generates a signed HS256 JWT for the given Principal with lifetime ttl.
func (tm *TokenManager) Issue(user Principal, ttl time.Duration) (string, error) {
	if tm == nil || len(tm.signingKey) < minSigningKeyLen {
		return "", errors.New("auth: token manager is not initialized")
	}
	if user.UserID == uuid.Nil {
		return "", errors.New("auth: user_id cannot be empty")
	}
	if strings.TrimSpace(user.Username) == "" {
		return "", errors.New("auth: username cannot be empty")
	}
	if !user.Role.Valid() {
		return "", fmt.Errorf("auth: invalid role %q", user.Role)
	}
	if ttl <= 0 {
		return "", errors.New("auth: ttl must be positive")
	}

	now := tm.now().UTC()
	claims := tokenClaims{
		Username:    user.Username,
		DisplayName: user.DisplayName,
		Role:        user.Role,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    jwtIssuer,
			Subject:   user.UserID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(tm.signingKey)
	if err != nil {
		return "", fmt.Errorf("auth: sign token: %w", err)
	}
	return signed, nil
}

// Parse verifies a JWT string and returns the embedded Principal.
func (tm *TokenManager) Parse(tokenStr string) (Principal, error) {
	if tm == nil || len(tm.signingKey) < minSigningKeyLen {
		return Principal{}, errors.New("auth: token manager is not initialized")
	}
	if strings.TrimSpace(tokenStr) == "" {
		return Principal{}, errors.New("auth: token cannot be empty")
	}

	var claims tokenClaims
	parsed, err := jwt.ParseWithClaims(
		tokenStr,
		&claims,
		func(_ *jwt.Token) (any, error) {
			return tm.signingKey, nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(jwtIssuer),
		jwt.WithTimeFunc(tm.now),
	)
	if err != nil {
		return Principal{}, fmt.Errorf("auth: invalid token: %w", err)
	}
	if !parsed.Valid {
		return Principal{}, errors.New("auth: token is not valid")
	}

	uid, err := uuid.Parse(claims.Subject)
	if err != nil || uid == uuid.Nil {
		return Principal{}, errors.New("auth: invalid token subject")
	}
	if strings.TrimSpace(claims.Username) == "" {
		return Principal{}, errors.New("auth: token missing username")
	}
	if !claims.Role.Valid() {
		return Principal{}, fmt.Errorf("auth: invalid token role %q", claims.Role)
	}

	return Principal{
		UserID:      uid,
		Username:    claims.Username,
		DisplayName: claims.DisplayName,
		Role:        claims.Role,
	}, nil
}
