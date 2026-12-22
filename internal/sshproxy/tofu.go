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

package sshproxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

const (
	// HostKeyStatusUntrusted indicates no trusted host key is currently recorded for the target.
	HostKeyStatusUntrusted = "untrusted"
	// HostKeyStatusChanged indicates the presented host key differs from the stored trusted fingerprint.
	HostKeyStatusChanged = "changed"

	// HostKeyTargetVM identifies a target cloud VM host key check.
	HostKeyTargetVM = "vm"
	// HostKeyTargetBastion identifies a managed bastion host key check.
	HostKeyTargetBastion = "bastion"

	defaultHostKeyLookupTimeout = 5 * time.Second
)

// HostKeyChallenge is returned from TOFUChecker when a remote SSH host key is unseen or changed,
// aborting the SSH handshake until the user explicitly confirms trust.
type HostKeyChallenge struct {
	Target         string    `json:"target"`
	TargetID       uuid.UUID `json:"target_id,omitempty"`
	TargetIP       string    `json:"target_ip,omitempty"`
	Status         string    `json:"status"`
	KeyType        string    `json:"key_type"`
	OldFingerprint string    `json:"old_fingerprint,omitempty"`
	NewFingerprint string    `json:"new_fingerprint"`
}

func (e *HostKeyChallenge) Error() string {
	if e == nil {
		return "sshproxy: host key challenge"
	}
	if e.Status == HostKeyStatusChanged {
		return fmt.Sprintf("sshproxy: %s host key changed (old=%s, new=%s)", e.Target, e.OldFingerprint, e.NewFingerprint)
	}
	return fmt.Sprintf("sshproxy: %s host key is untrusted (fingerprint=%s)", e.Target, e.NewFingerprint)
}

// TrustedHostKey represents a persisted SSH host key record from PostgreSQL.
type TrustedHostKey struct {
	KeyType     string
	Fingerprint string
}

// HostKeyStore abstracts lookup of trusted SSH host key fingerprints for VMs and managed bastions.
type HostKeyStore interface {
	GetVMHostKey(ctx context.Context, vmID uuid.UUID, targetIP string) (TrustedHostKey, bool, error)
	GetBastionHostKey(ctx context.Context, bastionID uuid.UUID) (TrustedHostKey, bool, error)
}

// TOFUChecker implements Trust-On-First-Use SSH host key verification against HostKeyStore.
type TOFUChecker struct {
	ctx      context.Context
	store    HostKeyStore
	target   string
	targetID uuid.UUID
	targetIP string
}

// NewVMTOFUChecker constructs a TOFUChecker for a cloud VM instance and target IP.
func NewVMTOFUChecker(ctx context.Context, store HostKeyStore, vmID uuid.UUID, targetIP string) *TOFUChecker {
	return &TOFUChecker{
		ctx:      ctx,
		store:    store,
		target:   HostKeyTargetVM,
		targetID: vmID,
		targetIP: strings.TrimSpace(targetIP),
	}
}

// NewBastionTOFUChecker constructs a TOFUChecker for a managed bastion host.
func NewBastionTOFUChecker(ctx context.Context, store HostKeyStore, bastionID uuid.UUID, bastionHost string) *TOFUChecker {
	return &TOFUChecker{
		ctx:      ctx,
		store:    store,
		target:   HostKeyTargetBastion,
		targetID: bastionID,
		targetIP: strings.TrimSpace(bastionHost),
	}
}

// HostKeyCallback returns the ssh.HostKeyCallback function bound to this TOFUChecker.
func (c *TOFUChecker) HostKeyCallback() ssh.HostKeyCallback {
	return c.Check
}

// Check verifies the presented SSH server public key against the stored trusted fingerprint.
// Unseen or mismatched fingerprints return *HostKeyChallenge and abort the handshake.
func (c *TOFUChecker) Check(_ string, _ net.Addr, key ssh.PublicKey) error {
	if c == nil || c.store == nil {
		return errors.New("sshproxy: TOFU host key store is not initialized")
	}
	if key == nil {
		return errors.New("sshproxy: server presented nil host key")
	}
	if c.targetID == uuid.Nil {
		return errors.New("sshproxy: target ID is required for TOFU host key check")
	}

	lookupCtx := c.ctx
	if lookupCtx == nil {
		lookupCtx = context.Background()
	}
	lookupCtx, cancel := context.WithTimeout(lookupCtx, defaultHostKeyLookupTimeout)
	defer cancel()

	var (
		trusted TrustedHostKey
		found   bool
		err     error
	)
	switch c.target {
	case HostKeyTargetVM:
		trusted, found, err = c.store.GetVMHostKey(lookupCtx, c.targetID, c.targetIP)
	case HostKeyTargetBastion:
		trusted, found, err = c.store.GetBastionHostKey(lookupCtx, c.targetID)
	default:
		return fmt.Errorf("sshproxy: unsupported TOFU target %q", c.target)
	}
	if err != nil {
		return fmt.Errorf("sshproxy: lookup trusted host key: %w", err)
	}

	presentedFP := ssh.FingerprintSHA256(key)
	keyType := key.Type()
	storedFP := strings.TrimSpace(trusted.Fingerprint)

	if !found || storedFP == "" {
		return &HostKeyChallenge{
			Target:         c.target,
			TargetID:       c.targetID,
			TargetIP:       c.targetIP,
			Status:         HostKeyStatusUntrusted,
			KeyType:        keyType,
			NewFingerprint: presentedFP,
		}
	}

	if storedFP != presentedFP {
		return &HostKeyChallenge{
			Target:         c.target,
			TargetID:       c.targetID,
			TargetIP:       c.targetIP,
			Status:         HostKeyStatusChanged,
			KeyType:        keyType,
			OldFingerprint: storedFP,
			NewFingerprint: presentedFP,
		}
	}

	return nil
}
