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

package syncer

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/time/rate"
)

const (
	defaultRatePerSecond = 4.0
	defaultRateBurst     = 10
	defaultBackoffBase   = 30 * time.Second
	defaultBackoffMax    = 15 * time.Minute
)

// LimiterConfig configures per-account token bucket rate limiting and 429 exponential backoff.
type LimiterConfig struct {
	RatePerSecond float64
	Burst         int
	BackoffBase   time.Duration
	BackoffMax    time.Duration
	Now           func() time.Time
	Sleep         func(ctx context.Context, d time.Duration) error
}

type accountRateState struct {
	mu                   sync.Mutex
	limiter              *rate.Limiter
	consecutiveThrottles int
	backoffUntil         time.Time
}

// AccountLimiter enforces per-account token bucket rate limits and exponential 429 backoff.
type AccountLimiter struct {
	ratePerSec  rate.Limit
	burst       int
	backoffBase time.Duration
	backoffMax  time.Duration
	now         func() time.Time
	sleep       func(ctx context.Context, d time.Duration) error

	mu       sync.Mutex
	accounts map[uuid.UUID]*accountRateState
}

// NewAccountLimiter creates a per-account rate limiter with safe defaults (4 req/s, burst 10,
// 30s initial backoff doubling up to 15m).
func NewAccountLimiter(cfg LimiterConfig) *AccountLimiter {
	rps := cfg.RatePerSecond
	if rps <= 0 {
		rps = defaultRatePerSecond
	}
	burst := cfg.Burst
	if burst <= 0 {
		burst = defaultRateBurst
	}
	base := cfg.BackoffBase
	if base <= 0 {
		base = defaultBackoffBase
	}
	maxBackoff := cfg.BackoffMax
	if maxBackoff <= 0 {
		maxBackoff = defaultBackoffMax
	}
	if maxBackoff < base {
		maxBackoff = base
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := cfg.Sleep
	if sleepFn == nil {
		sleepFn = defaultContextSleep
	}

	return &AccountLimiter{
		ratePerSec:  rate.Limit(rps),
		burst:       burst,
		backoffBase: base,
		backoffMax:  maxBackoff,
		now:         nowFn,
		sleep:       sleepFn,
		accounts:    make(map[uuid.UUID]*accountRateState),
	}
}

func defaultContextSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (l *AccountLimiter) stateFor(accountID uuid.UUID) *accountRateState {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.accounts[accountID]
	if !ok {
		st = &accountRateState{
			limiter: rate.NewLimiter(l.ratePerSec, l.burst),
		}
		l.accounts[accountID] = st
	}
	return st
}

// Wait blocks until the account's token bucket grants a token or ctx is canceled.
func (l *AccountLimiter) Wait(ctx context.Context, accountID uuid.UUID) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	st := l.stateFor(accountID)

	st.mu.Lock()
	now := l.now()
	res := st.limiter.ReserveN(now, 1)
	delay := res.DelayFrom(now)
	st.mu.Unlock()

	if delay <= 0 {
		return nil
	}

	if err := l.sleep(ctx, delay); err != nil {
		st.mu.Lock()
		res.CancelAt(l.now())
		st.mu.Unlock()
		return err
	}
	return nil
}

// RecordThrottle records a 429/throttling response for accountID and returns the computed
// backoff deadline (30s -> 60s -> 120s -> ... capped at 15m).
func (l *AccountLimiter) RecordThrottle(accountID uuid.UUID) time.Time {
	st := l.stateFor(accountID)
	st.mu.Lock()
	defer st.mu.Unlock()

	st.consecutiveThrottles++
	dur := l.backoffBase
	for i := 1; i < st.consecutiveThrottles; i++ {
		if dur >= l.backoffMax {
			dur = l.backoffMax
			break
		}
		dur *= 2
	}
	if dur > l.backoffMax {
		dur = l.backoffMax
	}

	until := l.now().Add(dur)
	if until.After(st.backoffUntil) {
		st.backoffUntil = until
	}
	return st.backoffUntil
}

// InBackoff reports whether accountID is currently inside an active throttle backoff window.
func (l *AccountLimiter) InBackoff(accountID uuid.UUID) (bool, time.Time) {
	st := l.stateFor(accountID)
	st.mu.Lock()
	defer st.mu.Unlock()

	if st.backoffUntil.IsZero() || !l.now().Before(st.backoffUntil) {
		return false, time.Time{}
	}
	return true, st.backoffUntil
}

// ResetBackoff clears consecutive throttle count and active backoff for accountID after a success.
func (l *AccountLimiter) ResetBackoff(accountID uuid.UUID) {
	st := l.stateFor(accountID)
	st.mu.Lock()
	defer st.mu.Unlock()

	st.consecutiveThrottles = 0
	st.backoffUntil = time.Time{}
}

// SetBackoffUntil restores a persisted backoff deadline (e.g. loaded from cloud_accounts.backoff_until).
func (l *AccountLimiter) SetBackoffUntil(accountID uuid.UUID, until time.Time) {
	st := l.stateFor(accountID)
	st.mu.Lock()
	defer st.mu.Unlock()

	if until.After(st.backoffUntil) {
		st.backoffUntil = until
	}
}
