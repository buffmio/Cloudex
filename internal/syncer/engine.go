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
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oswald/cloudex/internal/cloud"
	"github.com/oswald/cloudex/internal/crypto"
	"yunion.io/x/cloudmux/pkg/cloudprovider"
)

const (
	defaultGlobalConcurrency     = 3
	defaultPerAccountConcurrency = 2
	defaultSchedulerTick         = 30 * time.Second
	defaultSyncInterval          = 5 * time.Minute
	defaultJitterMax             = 15 * time.Second
	defaultPostOpInterval        = 4 * time.Second
	defaultPostOpTimeout         = 4 * time.Minute
	waveBoundedConcurrency       = 2
)

// ErrAccountNotFound is returned when a sync is requested for an unknown cloud account ID.
var ErrAccountNotFound = errors.New("syncer: cloud account not found")

// ErrSyncInProgress is returned when an account sync is requested while one is already running for that account.
var ErrSyncInProgress = errors.New("syncer: account sync already in progress")

// EngineConfig configures the multi-cloud synchronization engine, concurrency caps,
// rate limiting, background scheduler, and post-operation poller.
type EngineConfig struct {
	GlobalConcurrency     int
	PerAccountConcurrency int
	RatePerSecond         float64
	RateBurst             int
	BackoffBase           time.Duration
	BackoffMax            time.Duration
	Limiter               *AccountLimiter
	SchedulerTick         time.Duration
	DefaultSyncInterval   time.Duration
	JitterMax             time.Duration
	PostOpInterval        time.Duration
	PostOpTimeout         time.Duration
	Now                   func() time.Time
	Sleep                 func(ctx context.Context, d time.Duration) error
	RandFloat64           func() float64
}

type regionSyncKey struct {
	accountID uuid.UUID
	regionID  string
}

type inflightRegionSync struct {
	taskID  uuid.UUID
	ready   chan struct{}
	initErr error
	done    chan struct{}
}

type sharedRegionRun struct {
	mu      sync.Mutex
	waiters int
	ctx     context.Context
	cancel  context.CancelFunc
	running chan struct{}
	done    chan struct{}
	stats   SyncStats
	err     error
}

// Engine orchestrates Wave 1-4 region synchronization, bounded concurrency, Singleflight
// deduplication, 429 exponential backoff, task cancellation, background scheduling, and post-op polling.
type Engine struct {
	store   Store
	factory cloud.AdapterFactory
	cipher  *crypto.Cipher
	limiter *AccountLimiter
	cfg     EngineConfig

	globalSem chan struct{}

	baseMu     sync.Mutex
	baseCtx    context.Context
	baseCancel context.CancelFunc
	started    bool
	wg         sync.WaitGroup

	mu              sync.Mutex
	accountSems     map[uuid.UUID]chan struct{}
	cancelFuncs     map[uuid.UUID]context.CancelFunc
	canceledTasks   map[uuid.UUID]bool
	taskDone        map[uuid.UUID]chan struct{}
	inflightRegions map[regionSyncKey]*inflightRegionSync
	sharedRegions   map[regionSyncKey]*sharedRegionRun
	inflightAccts   map[uuid.UUID]uuid.UUID
	nextSyncAt      map[uuid.UUID]time.Time
}

// NewEngine constructs an Engine backed by store, factory, and cipher.
func NewEngine(store Store, factory cloud.AdapterFactory, cipher *crypto.Cipher, cfg EngineConfig) *Engine {
	if cfg.GlobalConcurrency <= 0 {
		cfg.GlobalConcurrency = defaultGlobalConcurrency
	}
	if cfg.PerAccountConcurrency <= 0 {
		cfg.PerAccountConcurrency = defaultPerAccountConcurrency
	}
	if cfg.SchedulerTick <= 0 {
		cfg.SchedulerTick = defaultSchedulerTick
	}
	if cfg.DefaultSyncInterval <= 0 {
		cfg.DefaultSyncInterval = defaultSyncInterval
	}
	if cfg.JitterMax <= 0 {
		cfg.JitterMax = defaultJitterMax
	}
	if cfg.PostOpInterval <= 0 {
		cfg.PostOpInterval = defaultPostOpInterval
	}
	if cfg.PostOpTimeout <= 0 {
		cfg.PostOpTimeout = defaultPostOpTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = defaultContextSleep
	}
	if cfg.RandFloat64 == nil {
		cfg.RandFloat64 = rand.Float64
	}

	limiter := cfg.Limiter
	if limiter == nil {
		limiter = NewAccountLimiter(LimiterConfig{
			RatePerSecond: cfg.RatePerSecond,
			Burst:         cfg.RateBurst,
			BackoffBase:   cfg.BackoffBase,
			BackoffMax:    cfg.BackoffMax,
			Now:           cfg.Now,
			Sleep:         cfg.Sleep,
		})
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())

	return &Engine{
		store:           store,
		factory:         factory,
		cipher:          cipher,
		limiter:         limiter,
		cfg:             cfg,
		globalSem:       make(chan struct{}, cfg.GlobalConcurrency),
		baseCtx:         baseCtx,
		baseCancel:      baseCancel,
		accountSems:     make(map[uuid.UUID]chan struct{}),
		cancelFuncs:     make(map[uuid.UUID]context.CancelFunc),
		canceledTasks:   make(map[uuid.UUID]bool),
		taskDone:        make(map[uuid.UUID]chan struct{}),
		inflightRegions: make(map[regionSyncKey]*inflightRegionSync),
		sharedRegions:   make(map[regionSyncKey]*sharedRegionRun),
		inflightAccts:   make(map[uuid.UUID]uuid.UUID),
		nextSyncAt:      make(map[uuid.UUID]time.Time),
	}
}

// NewPGEngine constructs an Engine backed by a PostgreSQL connection pool.
func NewPGEngine(pool *pgxpool.Pool, factory cloud.AdapterFactory, cipher *crypto.Cipher, cfg EngineConfig) *Engine {
	return NewEngine(NewPGStore(pool), factory, cipher, cfg)
}

// Limiter returns the Engine's per-account AccountLimiter for reuse by API write handlers.
func (e *Engine) Limiter() *AccountLimiter {
	return e.limiter
}

// Start launches the jittered background sync scheduler until ctx is canceled.
// Calling Start multiple times is safe and idempotent.
func (e *Engine) Start(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}

	e.baseMu.Lock()
	if e.started {
		e.baseMu.Unlock()
		return
	}
	e.started = true
	runCtx, cancel := context.WithCancel(ctx)
	oldCancel := e.baseCancel
	e.baseCtx = runCtx
	e.baseCancel = cancel
	if oldCancel != nil {
		oldCancel()
	}
	e.baseMu.Unlock()

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer cancel()

		// Slight initial jitter before the first scheduled pass so multi-replica / restart bursts spread out.
		initialDelay := e.randomJitter()
		if initialDelay > 0 && initialDelay < 2*time.Second {
			_ = e.cfg.Sleep(runCtx, initialDelay)
		}
		if runCtx.Err() == nil {
			_ = e.RunScheduledOnce(runCtx)
		}

		ticker := time.NewTicker(e.cfg.SchedulerTick)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				_ = e.RunScheduledOnce(runCtx)
			}
		}
	}()
}

// Shutdown cancels running tasks and waits for all background workers to exit or ctx to expire.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.baseMu.Lock()
	cancel := e.baseCancel
	e.baseMu.Unlock()
	if cancel != nil {
		cancel()
	}
	return e.WaitIdle(ctx)
}

// WaitIdle waits until all active sync tasks and post-op pollers finish, or ctx is canceled.
func (e *Engine) WaitIdle(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WaitTask blocks until taskID finishes (if still in flight) and checks its persisted outcome.
func (e *Engine) WaitTask(ctx context.Context, taskID uuid.UUID) error {
	e.mu.Lock()
	done := e.taskDone[taskID]
	e.mu.Unlock()

	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	task, ok, err := e.store.GetSyncTask(ctx, taskID)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	switch task.Status {
	case "canceled":
		return context.Canceled
	case "failed":
		if task.ErrorMessage != "" {
			return errors.New(task.ErrorMessage)
		}
		return errors.New("syncer: task failed")
	default:
		return nil
	}
}

// RunScheduledOnce inspects all accounts and triggers scheduled syncs for accounts that are due
// and not currently inside an active 429 throttle backoff window.
func (e *Engine) RunScheduledOnce(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	accounts, err := e.store.ListAccounts(ctx)
	if err != nil {
		return err
	}

	now := e.cfg.Now()
	for _, acc := range accounts {
		if err := ctx.Err(); err != nil {
			return err
		}

		// Sync persisted DB backoff state with in-memory limiter.
		if acc.BackoffUntil != nil && now.Before(*acc.BackoffUntil) {
			e.limiter.SetBackoffUntil(acc.ID, *acc.BackoffUntil)
		}
		if acc.SyncIntervalMinutes == 0 {
			e.mu.Lock()
			delete(e.nextSyncAt, acc.ID)
			e.mu.Unlock()
			continue
		}
		if inBackoff, _ := e.limiter.InBackoff(acc.ID); inBackoff {
			continue
		}

		interval := time.Duration(acc.SyncIntervalMinutes) * time.Minute
		if interval < 0 {
			interval = e.cfg.DefaultSyncInterval
		}

		e.mu.Lock()
		_, alreadySyncing := e.inflightAccts[acc.ID]
		due, hasDue := e.nextSyncAt[acc.ID]
		if !hasDue {
			if acc.LastSyncAt == nil {
				due = now
			} else {
				due = acc.LastSyncAt.Add(interval).Add(e.randomJitter())
			}
			e.nextSyncAt[acc.ID] = due
		}
		e.mu.Unlock()

		if alreadySyncing || now.Before(due) {
			continue
		}

		if _, err := e.TriggerAccountSync(ctx, acc.ID, "scheduled"); err == nil {
			e.mu.Lock()
			e.nextSyncAt[acc.ID] = e.cfg.Now().Add(interval).Add(e.randomJitter())
			e.mu.Unlock()
		}
	}
	return nil
}

func (e *Engine) randomJitter() time.Duration {
	if e.cfg.JitterMax <= 0 {
		return 0
	}
	f := e.cfg.RandFloat64()
	if f < 0 {
		f = 0
	}
	if f >= 1 {
		f = 0.999999
	}
	return time.Duration(f * float64(e.cfg.JitterMax))
}

// TriggerAccountSync creates a parent sync_tasks row (parent_id=NULL) and one child
// sync_tasks row per enabled region, executing them asynchronously under concurrency caps.
func (e *Engine) TriggerAccountSync(ctx context.Context, accountID uuid.UUID, source string) (uuid.UUID, error) {
	if err := ctx.Err(); err != nil {
		return uuid.Nil, err
	}
	acc, found, err := e.store.GetAccount(ctx, accountID)
	if err != nil {
		return uuid.Nil, err
	}
	if !found {
		return uuid.Nil, ErrAccountNotFound
	}
	if strings.TrimSpace(source) == "" {
		source = "manual"
	}

	parentID := uuid.New()
	e.mu.Lock()
	if existingID, busy := e.inflightAccts[accountID]; busy && existingID != uuid.Nil {
		e.mu.Unlock()
		return uuid.Nil, ErrSyncInProgress
	}
	e.inflightAccts[accountID] = parentID
	e.mu.Unlock()

	launched := false
	defer func() {
		if !launched {
			e.mu.Lock()
			if cur, ok := e.inflightAccts[accountID]; ok && cur == parentID {
				delete(e.inflightAccts, accountID)
			}
			e.mu.Unlock()
		}
	}()

	regions, err := e.store.ListEnabledRegions(ctx, accountID)
	if err != nil {
		return uuid.Nil, err
	}

	now := e.cfg.Now()

	if len(regions) == 0 {
		fin := now
		if err := e.store.CreateSyncTask(ctx, SyncTask{
			ID:            parentID,
			AccountID:     accountID,
			TriggerSource: source,
			Status:        "succeeded",
			Stats:         SyncStats{RegionsTotal: 0},
			StartedAt:     now,
			FinishedAt:    &fin,
		}); err != nil {
			return uuid.Nil, err
		}
		return parentID, nil
	}

	if err := e.store.CreateSyncTask(ctx, SyncTask{
		ID:            parentID,
		AccountID:     accountID,
		TriggerSource: source,
		Status:        "running",
		Stats:         SyncStats{RegionsTotal: len(regions)},
		StartedAt:     now,
	}); err != nil {
		return uuid.Nil, err
	}

	parentCtx, parentCancel := context.WithCancel(e.getBaseCtx())
	parentDone := make(chan struct{})

	type childTaskSpec struct {
		taskID   uuid.UUID
		regionID string
		ctx      context.Context
		cancel   context.CancelFunc
		done     chan struct{}
	}
	children := make([]childTaskSpec, 0, len(regions))

	e.mu.Lock()
	e.cancelFuncs[parentID] = parentCancel
	e.taskDone[parentID] = parentDone
	for _, r := range regions {
		cID := uuid.New()
		cCtx, cCancel := context.WithCancel(parentCtx)
		cDone := make(chan struct{})
		e.cancelFuncs[cID] = cCancel
		e.taskDone[cID] = cDone
		children = append(children, childTaskSpec{
			taskID:   cID,
			regionID: r.RegionID,
			ctx:      cCtx,
			cancel:   cCancel,
			done:     cDone,
		})
	}
	e.mu.Unlock()

	for _, ch := range children {
		if err := e.store.CreateSyncTask(ctx, SyncTask{
			ID:            ch.taskID,
			ParentID:      &parentID,
			AccountID:     accountID,
			RegionID:      ch.regionID,
			TriggerSource: source,
			Status:        "pending",
			StartedAt:     now,
		}); err != nil {
			parentCancel()
			e.cleanupTask(parentID, parentDone)
			e.mu.Lock()
			if cur, ok := e.inflightAccts[accountID]; ok && cur == parentID {
				delete(e.inflightAccts, accountID)
			}
			for _, c := range children {
				c.cancel()
				delete(e.cancelFuncs, c.taskID)
				close(c.done)
				delete(e.taskDone, c.taskID)
			}
			e.mu.Unlock()
			return uuid.Nil, err
		}
	}

	launched = true
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer parentCancel()
		defer func() {
			e.mu.Lock()
			if cur, ok := e.inflightAccts[accountID]; ok && cur == parentID {
				delete(e.inflightAccts, accountID)
			}
			e.mu.Unlock()
			e.cleanupTask(parentID, parentDone)
		}()

		var childWG sync.WaitGroup
		var aggMu sync.Mutex
		agg := SyncStats{RegionsTotal: len(children)}
		var firstErr, throttleErr string
		var anyFailed, anyThrottled, anyCanceled bool

		for _, ch := range children {
			ch := ch
			childWG.Add(1)
			go func() {
				defer childWG.Done()
				stats, err := e.executeRegionTask(ch.ctx, acc, ch.regionID, ch.taskID, ch.done, nil, true)
				ch.cancel()

				aggMu.Lock()
				defer aggMu.Unlock()
				mergeSyncStats(&agg, stats)
				if err != nil {
					if e.isTaskCanceled(ch.taskID) || e.isTaskCanceled(parentID) || errors.Is(err, context.Canceled) {
						anyCanceled = true
					} else {
						anyFailed = true
						agg.RegionsFailed++
						if cloud.IsThrottleError(err) {
							anyThrottled = true
							if throttleErr == "" {
								throttleErr = fmt.Sprintf("%s: %v", ch.regionID, err)
							}
						}
						if firstErr == "" {
							firstErr = fmt.Sprintf("%s: %v", ch.regionID, err)
						}
					}
				} else {
					agg.RegionsDone++
				}
			}()
		}

		childWG.Wait()

		fin := e.cfg.Now()
		agg.DurationMS = fin.Sub(now).Milliseconds()
		status := "succeeded"
		if e.isTaskCanceled(parentID) || (anyCanceled && !anyFailed) {
			status = "canceled"
			if firstErr == "" {
				firstErr = "sync canceled"
			}
		} else if anyFailed {
			status = "failed"
			if anyThrottled && throttleErr != "" {
				firstErr = throttleErr
			}
			if anyThrottled {
				if inBackoff, until := e.limiter.InBackoff(acc.ID); inBackoff {
					_ = e.store.UpdateAccountHealth(e.persistCtx(), acc.ID, AccountHealthUpdate{
						HealthStatus:       "throttled",
						LastError:          firstErr,
						UpdateBackoffUntil: true,
						BackoffUntil:       &until,
					})
				}
			} else {
				_ = e.store.UpdateAccountHealth(e.persistCtx(), acc.ID, AccountHealthUpdate{
					HealthStatus: "error",
					LastError:    firstErr,
				})
			}
		} else {
			e.limiter.ResetBackoff(acc.ID)
			_ = e.store.UpdateAccountHealth(e.persistCtx(), acc.ID, AccountHealthUpdate{
				HealthStatus:       "healthy",
				LastError:          "",
				UpdateLastSyncAt:   true,
				LastSyncAt:         &fin,
				UpdateBackoffUntil: true,
				BackoffUntil:       nil,
			})
		}
		_ = e.store.UpdateSyncTask(e.persistCtx(), parentID, status, agg, firstErr, &fin)
	}()

	return parentID, nil
}

// TriggerRegionSync schedules a region-level sync task, deduplicating concurrent triggers
// for the same (accountID, regionID) via inflight tracking + singleflight.
func (e *Engine) TriggerRegionSync(ctx context.Context, accountID uuid.UUID, regionID string, source string) (uuid.UUID, error) {
	if err := ctx.Err(); err != nil {
		return uuid.Nil, err
	}
	regionID = strings.TrimSpace(regionID)
	if regionID == "" {
		return uuid.Nil, errors.New("syncer: regionID cannot be empty")
	}
	acc, found, err := e.store.GetAccount(ctx, accountID)
	if err != nil {
		return uuid.Nil, err
	}
	if !found {
		return uuid.Nil, ErrAccountNotFound
	}
	if strings.TrimSpace(source) == "" {
		source = "manual"
	}

	key := regionSyncKey{accountID: accountID, regionID: regionID}
	now := e.cfg.Now()

	var (
		taskID  uuid.UUID
		taskCtx context.Context
		cancel  context.CancelFunc
		done    chan struct{}
		flight  *inflightRegionSync
	)

	for {
		e.mu.Lock()
		if existing, ok := e.inflightRegions[key]; ok {
			e.mu.Unlock()
			select {
			case <-existing.ready:
			case <-ctx.Done():
				return uuid.Nil, ctx.Err()
			}
			if existing.initErr == nil {
				return existing.taskID, nil
			}
			if errors.Is(existing.initErr, context.Canceled) {
				continue
			}
			return uuid.Nil, existing.initErr
		}

		taskID = uuid.New()
		taskCtx, cancel = context.WithCancel(e.getBaseCtx())
		done = make(chan struct{})
		flight = &inflightRegionSync{
			taskID: taskID,
			ready:  make(chan struct{}),
			done:   done,
		}
		e.inflightRegions[key] = flight
		e.mu.Unlock()
		break
	}

	if err := e.store.CreateSyncTask(ctx, SyncTask{
		ID:            taskID,
		AccountID:     accountID,
		RegionID:      regionID,
		TriggerSource: source,
		Status:        "pending",
		Stats:         SyncStats{RegionsTotal: 1},
		StartedAt:     now,
	}); err != nil {
		cancel()
		e.mu.Lock()
		if cur, ok := e.inflightRegions[key]; ok && cur == flight {
			delete(e.inflightRegions, key)
		}
		e.mu.Unlock()
		flight.initErr = err
		close(flight.ready)
		close(done)
		return uuid.Nil, err
	}

	e.mu.Lock()
	e.cancelFuncs[taskID] = cancel
	e.taskDone[taskID] = done
	e.mu.Unlock()

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer cancel()
		_, _ = e.executeRegionTask(taskCtx, acc, regionID, taskID, done, flight, false)
	}()

	close(flight.ready)
	return taskID, nil
}

// CancelTask cancels an active account or region sync task by ID.
func (e *Engine) CancelTask(taskID uuid.UUID) bool {
	if taskID == uuid.Nil {
		return false
	}
	e.mu.Lock()
	cancel, ok := e.cancelFuncs[taskID]
	if ok {
		e.canceledTasks[taskID] = true
	}
	e.mu.Unlock()
	if !ok {
		return false
	}
	cancel()
	return true
}

func (e *Engine) executeRegionTask(
	ctx context.Context,
	acc AccountRecord,
	regionID string,
	taskID uuid.UUID,
	done chan struct{},
	flight *inflightRegionSync,
	isAccountChild bool,
) (SyncStats, error) {
	defer func() {
		if flight != nil {
			key := regionSyncKey{accountID: acc.ID, regionID: regionID}
			e.mu.Lock()
			if cur, ok := e.inflightRegions[key]; ok && cur == flight {
				delete(e.inflightRegions, key)
			}
			e.mu.Unlock()
		}
		e.cleanupTask(taskID, done)
	}()

	started := e.cfg.Now()

	if err := ctx.Err(); err != nil {
		e.finishFailedOrCanceledTask(taskID, started, SyncStats{}, err)
		return SyncStats{}, err
	}

	stats, runErr, canceled := e.runSharedRegion(ctx, acc, regionID, func() {
		_ = e.store.UpdateSyncTask(e.persistCtx(), taskID, "running", SyncStats{}, "", nil)
	})

	fin := e.cfg.Now()
	stats.DurationMS = fin.Sub(started).Milliseconds()

	if runErr != nil {
		if canceled || e.isTaskCanceled(taskID) || (ctx.Err() != nil && errors.Is(runErr, context.Canceled)) {
			_ = e.store.UpdateSyncTask(e.persistCtx(), taskID, "canceled", stats, "sync canceled", &fin)
			return stats, runErr
		}

		if cloud.IsThrottleError(runErr) {
			until := e.limiter.RecordThrottle(acc.ID)
			_ = e.store.UpdateAccountHealth(e.persistCtx(), acc.ID, AccountHealthUpdate{
				HealthStatus:       "throttled",
				LastError:          runErr.Error(),
				UpdateBackoffUntil: true,
				BackoffUntil:       &until,
			})
		} else if !isAccountChild {
			_ = e.store.UpdateAccountHealth(e.persistCtx(), acc.ID, AccountHealthUpdate{
				HealthStatus: "error",
				LastError:    runErr.Error(),
			})
		}

		_ = e.store.UpdateSyncTask(e.persistCtx(), taskID, "failed", stats, runErr.Error(), &fin)
		return stats, runErr
	}

	if !isAccountChild && !e.isAccountSyncActive(acc.ID) {
		e.limiter.ResetBackoff(acc.ID)
		_ = e.store.UpdateAccountHealth(e.persistCtx(), acc.ID, AccountHealthUpdate{
			HealthStatus:       "healthy",
			LastError:          "",
			UpdateLastSyncAt:   true,
			LastSyncAt:         &fin,
			UpdateBackoffUntil: true,
			BackoffUntil:       nil,
		})
	}
	_ = e.store.UpdateSyncTask(e.persistCtx(), taskID, "succeeded", stats, "", &fin)
	return stats, nil
}

func (e *Engine) isAccountSyncActive(accountID uuid.UUID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, active := e.inflightAccts[accountID]
	return active
}

func (e *Engine) runSharedRegion(waiterCtx context.Context, acc AccountRecord, regionID string, onRunning func()) (SyncStats, error, bool) {
	key := regionSyncKey{accountID: acc.ID, regionID: regionID}

	e.mu.Lock()
	run, exists := e.sharedRegions[key]
	if !exists {
		runCtx, runCancel := context.WithCancel(e.getBaseCtx())
		run = &sharedRegionRun{
			waiters: 1,
			ctx:     runCtx,
			cancel:  runCancel,
			running: make(chan struct{}),
			done:    make(chan struct{}),
		}
		e.sharedRegions[key] = run
		e.mu.Unlock()

		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			defer runCancel()
			defer func() {
				e.mu.Lock()
				if cur, ok := e.sharedRegions[key]; ok && cur == run {
					delete(e.sharedRegions, key)
				}
				e.mu.Unlock()
				close(run.done)
			}()

			// Acquire per-account semaphore FIRST, then global semaphore inside the singleflight
			// leader so coalesced followers never hold duplicate semaphore slots.
			accSem := e.accountSemFor(acc.ID)
			if err := acquireSem(run.ctx, accSem); err != nil {
				run.err = err
				return
			}
			defer func() { <-accSem }()

			if err := acquireSem(run.ctx, e.globalSem); err != nil {
				run.err = err
				return
			}
			defer func() { <-e.globalSem }()

			if err := run.ctx.Err(); err != nil {
				run.err = err
				return
			}

			close(run.running)
			run.stats, run.err = e.runRegionPipeline(run.ctx, acc, regionID)
		}()
	} else {
		run.waiters++
		e.mu.Unlock()
	}

	select {
	case <-run.running:
		if onRunning != nil {
			onRunning()
		}
	case <-run.done:
		return run.stats, run.err, false
	case <-waiterCtx.Done():
		e.releaseSharedWaiter(key, run)
		return SyncStats{}, waiterCtx.Err(), true
	}

	select {
	case <-run.done:
		return run.stats, run.err, false
	case <-waiterCtx.Done():
		e.releaseSharedWaiter(key, run)
		return SyncStats{}, waiterCtx.Err(), true
	}
}

func (e *Engine) releaseSharedWaiter(key regionSyncKey, run *sharedRegionRun) {
	e.mu.Lock()
	run.waiters--
	remaining := run.waiters
	if remaining == 0 {
		if cur, ok := e.sharedRegions[key]; ok && cur == run {
			delete(e.sharedRegions, key)
		}
	}
	e.mu.Unlock()

	if remaining == 0 {
		run.cancel()
		<-run.done
	}
}

func (e *Engine) finishFailedOrCanceledTask(taskID uuid.UUID, started time.Time, stats SyncStats, err error) {
	fin := e.cfg.Now()
	stats.DurationMS = fin.Sub(started).Milliseconds()
	if e.isTaskCanceled(taskID) || errors.Is(err, context.Canceled) {
		_ = e.store.UpdateSyncTask(e.persistCtx(), taskID, "canceled", stats, "sync canceled", &fin)
		return
	}
	_ = e.store.UpdateSyncTask(e.persistCtx(), taskID, "failed", stats, err.Error(), &fin)
}

func (e *Engine) runRegionPipeline(ctx context.Context, acc AccountRecord, regionID string) (SyncStats, error) {
	var stats SyncStats

	regAdapter, err := e.openRegionAdapter(ctx, acc, regionID)
	if err != nil {
		return stats, err
	}

	// Wave 1 (serial): ListZones
	if err := e.waitCallBoundary(ctx, acc.ID); err != nil {
		return stats, err
	}
	zones, err := regAdapter.ListZones(ctx)
	if err != nil {
		return stats, err
	}
	stats.Zones = len(zones)
	if err := e.store.SaveZones(ctx, acc.Provider, acc.CloudEnv, regionID, zones, e.cfg.Now()); err != nil {
		return stats, err
	}

	// Wave 2a (serial): ListVpcsWithSubnets
	if err := e.waitCallBoundary(ctx, acc.ID); err != nil {
		return stats, err
	}
	vpcs, subnets, err := regAdapter.ListVpcsWithSubnets(ctx)
	if err != nil {
		return stats, err
	}
	now := e.cfg.Now()
	if stats.VPCs, err = syncDiffResource(ctx, e.store.ListRegionVPCs, e.store.ApplyVPCDiff, acc, regionID, vpcs, func(v cloud.CloudVpc) string { return v.ExternalID }, equalVpc, now); err != nil {
		return stats, err
	}
	if stats.Subnets, err = syncDiffResource(ctx, e.store.ListRegionSubnets, e.store.ApplySubnetDiff, acc, regionID, subnets, func(s cloud.CloudSubnet) string { return s.ExternalID }, equalSubnet, now); err != nil {
		return stats, err
	}

	// Wave 2b (bounded concurrency = 2): ListEips + ListSecurityGroups
	if err := ctx.Err(); err != nil {
		return stats, err
	}
	var eips []cloud.CloudEip
	var sgs []cloud.CloudSecGroup
	if err := runBounded2(ctx,
		func(wCtx context.Context) error {
			if err := e.waitCallBoundary(wCtx, acc.ID); err != nil {
				return err
			}
			var callErr error
			eips, callErr = regAdapter.ListEips(wCtx)
			return callErr
		},
		func(wCtx context.Context) error {
			if err := e.waitCallBoundary(wCtx, acc.ID); err != nil {
				return err
			}
			var callErr error
			sgs, callErr = regAdapter.ListSecurityGroups(wCtx)
			return callErr
		},
	); err != nil {
		return stats, err
	}
	if stats.SecurityGroups, err = syncDiffResource(ctx, e.store.ListRegionSecurityGroups, e.store.ApplySecurityGroupDiff, acc, regionID, sgs, func(s cloud.CloudSecGroup) string { return s.ExternalID }, equalSecGroup, e.cfg.Now()); err != nil {
		return stats, err
	}

	// Wave 3 (bounded concurrency = 2): ListDisks + ListVMs, followed by pure in-memory association
	if err := ctx.Err(); err != nil {
		return stats, err
	}
	var disks []cloud.CloudDisk
	var vms []cloud.CloudVM
	if err := runBounded2(ctx,
		func(wCtx context.Context) error {
			if err := e.waitCallBoundary(wCtx, acc.ID); err != nil {
				return err
			}
			var callErr error
			disks, callErr = regAdapter.ListDisks(wCtx)
			return callErr
		},
		func(wCtx context.Context) error {
			if err := e.waitCallBoundary(wCtx, acc.ID); err != nil {
				return err
			}
			var callErr error
			vms, callErr = regAdapter.ListVMs(wCtx)
			return callErr
		},
	); err != nil {
		return stats, err
	}
	if err := ctx.Err(); err != nil {
		return stats, err
	}

	assoc := AssociateRegionResources(vms, disks, eips, sgs)
	now = e.cfg.Now()
	if stats.EIPs, err = syncDiffResource(ctx, e.store.ListRegionEIPs, e.store.ApplyEIPDiff, acc, regionID, assoc.Eips, func(ep cloud.CloudEip) string { return ep.ExternalID }, equalEip, now); err != nil {
		return stats, err
	}
	if stats.Disks, err = syncDiffResource(ctx, e.store.ListRegionDisks, e.store.ApplyDiskDiff, acc, regionID, assoc.Disks, func(d cloud.CloudDisk) string { return d.ExternalID }, equalDisk, now); err != nil {
		return stats, err
	}
	if stats.VMs, err = syncDiffResource(ctx, e.store.ListRegionVMs, e.store.ApplyVMDiff, acc, regionID, assoc.VMs, func(v cloud.CloudVM) string { return v.ExternalID }, equalVM, now); err != nil {
		return stats, err
	}

	// Wave 4 (bounded concurrency = 2): ListSnapshots + ListOwnImages
	if err := ctx.Err(); err != nil {
		return stats, err
	}
	var snapshots []cloud.CloudSnapshot
	var images []cloud.CloudImage
	if err := runBounded2(ctx,
		func(wCtx context.Context) error {
			if err := e.waitCallBoundary(wCtx, acc.ID); err != nil {
				return err
			}
			var callErr error
			snapshots, callErr = regAdapter.ListSnapshots(wCtx)
			return callErr
		},
		func(wCtx context.Context) error {
			if err := e.waitCallBoundary(wCtx, acc.ID); err != nil {
				return err
			}
			var callErr error
			images, callErr = regAdapter.ListOwnImages(wCtx)
			return callErr
		},
	); err != nil {
		return stats, err
	}
	if err := ctx.Err(); err != nil {
		return stats, err
	}

	now = e.cfg.Now()
	if stats.Snapshots, err = syncDiffResource(ctx, e.store.ListRegionSnapshots, e.store.ApplySnapshotDiff, acc, regionID, snapshots, func(sn cloud.CloudSnapshot) string { return sn.ExternalID }, equalSnapshot, now); err != nil {
		return stats, err
	}
	if stats.Images, err = syncDiffResource(ctx, e.store.ListRegionImages, e.store.ApplyImageDiff, acc, regionID, images, func(im cloud.CloudImage) string { return im.ExternalID }, equalImage, now); err != nil {
		return stats, err
	}

	if err := e.store.UpdateRegionSyncState(ctx, acc.ID, regionID, len(assoc.VMs), now); err != nil {
		return stats, err
	}
	return stats, nil
}

func syncDiffResource[T any](
	ctx context.Context,
	listLocal func(context.Context, uuid.UUID, string) (map[string]T, error),
	applyDiff func(context.Context, uuid.UUID, cloud.Provider, string, DiffResult[T], time.Time) error,
	acc AccountRecord,
	regionID string,
	remoteSlice []T,
	extIDFn func(T) string,
	equalFn func(a, b T) bool,
	syncedAt time.Time,
) (ResourceDiffStats, error) {
	localMap, err := listLocal(ctx, acc.ID, regionID)
	if err != nil {
		return ResourceDiffStats{}, err
	}
	remoteMap := make(map[string]T, len(remoteSlice))
	for _, item := range remoteSlice {
		id := extIDFn(item)
		if id != "" {
			remoteMap[id] = item
		}
	}
	diff := DiffSets(localMap, remoteMap, equalFn)
	if err := applyDiff(ctx, acc.ID, acc.Provider, regionID, diff, syncedAt); err != nil {
		return ResourceDiffStats{}, err
	}
	return ResourceDiffStats{
		Created: len(diff.ToCreate),
		Updated: len(diff.ToUpdate),
		Deleted: len(diff.ToSoftDelete),
	}, nil
}

func runBounded2(ctx context.Context, fn1, fn2 func(context.Context) error) error {
	waveCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	sem := make(chan struct{}, waveBoundedConcurrency)
	errs := make(chan error, 2)
	var wg sync.WaitGroup

	run := func(fn func(context.Context) error) {
		defer wg.Done()
		if err := acquireSem(waveCtx, sem); err != nil {
			errs <- err
			return
		}
		defer func() { <-sem }()
		if err := fn(waveCtx); err != nil {
			errs <- err
			cancel()
		}
	}

	wg.Add(2)
	go run(fn1)
	go run(fn2)
	wg.Wait()
	close(errs)

	var nonCancelErr error
	var firstErr error
	for err := range errs {
		if err == nil {
			continue
		}
		if firstErr == nil {
			firstErr = err
		}
		if ctx.Err() == nil && cloud.IsThrottleError(err) {
			return err
		}
		if ctx.Err() == nil && !errors.Is(err, context.Canceled) && nonCancelErr == nil {
			nonCancelErr = err
		}
	}
	if nonCancelErr != nil {
		return nonCancelErr
	}
	return firstErr
}

func (e *Engine) waitCallBoundary(ctx context.Context, accountID uuid.UUID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return e.limiter.Wait(ctx, accountID)
}

func (e *Engine) openRegionAdapter(ctx context.Context, acc AccountRecord, regionID string) (cloud.RegionAdapter, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	spec, err := e.decryptAccountSpec(acc)
	if err != nil {
		return nil, err
	}
	prov, err := e.factory.Open(ctx, spec)
	if err != nil {
		return nil, err
	}
	reg, err := prov.Region(regionID)
	if err != nil {
		return nil, err
	}
	return reg, nil
}

func (e *Engine) decryptAccountSpec(acc AccountRecord) (cloud.AccountSpec, error) {
	spec := cloud.AccountSpec{
		ID:       acc.ID.String(),
		Name:     acc.Name,
		Provider: acc.Provider,
		CloudEnv: acc.CloudEnv,
		ProxyURL: acc.ProxyURL,
	}
	if len(acc.CredentialsEnc) == 0 {
		return spec, nil
	}
	if e.cipher == nil {
		return cloud.AccountSpec{}, errors.New("syncer: cipher is required to decrypt account credentials")
	}
	plain, err := e.cipher.Decrypt(acc.CredentialsEnc)
	if err != nil {
		return cloud.AccountSpec{}, fmt.Errorf("syncer: decrypt account %s credentials: %w", acc.ID, err)
	}
	if err := json.Unmarshal(plain, &spec); err != nil {
		return cloud.AccountSpec{}, fmt.Errorf("syncer: unmarshal account %s credentials: %w", acc.ID, err)
	}
	// Always keep authoritative metadata from cloud_accounts row.
	spec.ID = acc.ID.String()
	spec.Name = acc.Name
	spec.Provider = acc.Provider
	if spec.CloudEnv == "" {
		spec.CloudEnv = acc.CloudEnv
	}
	if spec.ProxyURL == "" {
		spec.ProxyURL = acc.ProxyURL
	}
	return spec, nil
}

// RefreshVM fetches a single VM from the cloud provider and persists its updated state
// (or soft-deletes it locally when the cloud reports ErrNotFound).
func (e *Engine) RefreshVM(ctx context.Context, accountID uuid.UUID, regionID, externalID string) error {
	_, err := e.refreshVMWithState(ctx, accountID, regionID, externalID)
	return err
}

func (e *Engine) refreshVMWithState(ctx context.Context, accountID uuid.UUID, regionID, externalID string) (*cloud.CloudVM, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	acc, found, err := e.store.GetAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrAccountNotFound
	}
	reg, err := e.openRegionAdapter(ctx, acc, regionID)
	if err != nil {
		return nil, err
	}
	if err := e.waitCallBoundary(ctx, accountID); err != nil {
		return nil, err
	}

	vm, err := reg.GetVM(ctx, externalID)
	now := e.cfg.Now()
	if err != nil {
		if isNotFoundError(err) {
			if sdErr := e.store.SoftDeleteSingleVM(ctx, accountID, regionID, externalID, now); sdErr != nil {
				return nil, sdErr
			}
			if cnt, cntErr := e.store.CountActiveRegionVMs(ctx, accountID, regionID); cntErr == nil {
				_ = e.store.UpdateRegionSyncState(ctx, accountID, regionID, cnt, now)
			}
			return nil, cloudprovider.ErrNotFound
		}
		if cloud.IsThrottleError(err) {
			until := e.limiter.RecordThrottle(accountID)
			_ = e.store.UpdateAccountHealth(e.persistCtx(), accountID, AccountHealthUpdate{
				HealthStatus:       "throttled",
				LastError:          err.Error(),
				UpdateBackoffUntil: true,
				BackoffUntil:       &until,
			})
		}
		return nil, err
	}

	if vm.RegionID == "" {
		vm.RegionID = regionID
	}
	if _, err := e.store.UpsertSingleVM(ctx, accountID, acc.Provider, regionID, vm, now); err != nil {
		return nil, err
	}
	if cnt, cntErr := e.store.CountActiveRegionVMs(ctx, accountID, regionID); cntErr == nil {
		_ = e.store.UpdateRegionSyncState(ctx, accountID, regionID, cnt, now)
	}
	e.limiter.ResetBackoff(accountID)
	return &vm, nil
}

// StartPostOpPoll spawns a background poller (every 4s up to 4 minutes by default) that
// refreshes VM state and updates vm_operations once targetStatuses is reached or timeout expires.
func (e *Engine) StartPostOpPoll(accountID uuid.UUID, regionID, vmExternalID string, targetStatuses []string, opID uuid.UUID) {
	pollCtx, cancel := context.WithTimeout(e.getBaseCtx(), e.cfg.PostOpTimeout)

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer cancel()

		targets := make([]string, 0, len(targetStatuses))
		wantsDeleted := false
		for _, s := range targetStatuses {
			trimmed := strings.ToLower(strings.TrimSpace(s))
			if trimmed == "" {
				continue
			}
			if trimmed == "deleted" || trimmed == "not_found" {
				wantsDeleted = true
			}
			targets = append(targets, trimmed)
		}

		if opID != uuid.Nil {
			vmUUID, _ := e.store.GetVMInstanceID(pollCtx, accountID, regionID, vmExternalID)
			_ = e.store.UpdateVMOperation(e.persistCtx(), opID, vmUUID, "running", "", nil)
		}

		triggerRegionSync := func(source string) {
			e.wg.Add(1)
			go func() {
				defer e.wg.Done()
				if e.getBaseCtx().Err() != nil {
					return
				}
				_, _ = e.TriggerRegionSync(e.persistCtx(), accountID, regionID, source)
			}()
		}

		for {
			if err := e.cfg.Sleep(pollCtx, e.cfg.PostOpInterval); err != nil {
				if opID != uuid.Nil {
					fin := e.cfg.Now()
					msg := "post-op poll canceled"
					if errors.Is(pollCtx.Err(), context.DeadlineExceeded) {
						msg = fmt.Sprintf("post-op poll timed out after %s waiting for status %v", e.cfg.PostOpTimeout, targets)
					}
					_ = e.store.UpdateVMOperation(e.persistCtx(), opID, nil, "failed", msg, &fin)
				}
				return
			}

			vm, err := e.refreshVMWithState(pollCtx, accountID, regionID, vmExternalID)
			if err != nil {
				if errors.Is(err, cloudprovider.ErrNotFound) && wantsDeleted {
					if opID != uuid.Nil {
						fin := e.cfg.Now()
						_ = e.store.UpdateVMOperation(e.persistCtx(), opID, nil, "succeeded", "", &fin)
					}
					triggerRegionSync("post_delete")
					return
				}
				if errors.Is(pollCtx.Err(), context.DeadlineExceeded) || errors.Is(pollCtx.Err(), context.Canceled) {
					if opID != uuid.Nil {
						fin := e.cfg.Now()
						_ = e.store.UpdateVMOperation(e.persistCtx(), opID, nil, "failed", err.Error(), &fin)
					}
					return
				}
				// Transient error (including 429 or eventual-consistency NotFound during CreateVM): keep polling until timeout.
				continue
			}

			vmUUID, _ := e.store.GetVMInstanceID(pollCtx, accountID, regionID, vm.ExternalID)
			curStatus := strings.ToLower(strings.TrimSpace(vm.Status))
			if len(targets) == 0 || slices.Contains(targets, curStatus) {
				if !wantsDeleted {
					if baseCtx := e.getBaseCtx(); baseCtx.Err() == nil {
						syncTimeout := 90 * time.Second
						if e.cfg.PostOpTimeout > 0 && e.cfg.PostOpTimeout < syncTimeout {
							syncTimeout = e.cfg.PostOpTimeout
						}
						syncCtx, syncCancel := context.WithTimeout(baseCtx, syncTimeout)
						taskID, syncErr := e.TriggerRegionSync(syncCtx, accountID, regionID, "post_op")
						if syncErr == nil && taskID != uuid.Nil {
							_ = e.WaitTask(syncCtx, taskID)
						}
						syncCancel()
					}
					if opID != uuid.Nil {
						fin := e.cfg.Now()
						_ = e.store.UpdateVMOperation(e.persistCtx(), opID, vmUUID, "succeeded", "", &fin)
					}
					return
				}

				if opID != uuid.Nil {
					fin := e.cfg.Now()
					_ = e.store.UpdateVMOperation(e.persistCtx(), opID, vmUUID, "succeeded", "", &fin)
				}
				if curStatus == "deleted" || curStatus == "not_found" {
					triggerRegionSync("post_delete")
				}
				return
			}
			if (curStatus == "error" || curStatus == "failed") && !slices.Contains(targets, curStatus) {
				if opID != uuid.Nil {
					fin := e.cfg.Now()
					_ = e.store.UpdateVMOperation(e.persistCtx(), opID, vmUUID, "failed", fmt.Sprintf("vm entered %s state", curStatus), &fin)
				}
				return
			}
		}
	}()
}

func (e *Engine) getBaseCtx() context.Context {
	e.baseMu.Lock()
	defer e.baseMu.Unlock()
	return e.baseCtx
}

func (e *Engine) persistCtx() context.Context {
	// Use a bounded background context for final task/operation status writes so
	// canceling a task never prevents recording "canceled"/"failed" in PostgreSQL.
	return context.Background()
}

func (e *Engine) accountSemFor(accountID uuid.UUID) chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	sem, ok := e.accountSems[accountID]
	if !ok {
		sem = make(chan struct{}, e.cfg.PerAccountConcurrency)
		e.accountSems[accountID] = sem
	}
	return sem
}

func (e *Engine) isTaskCanceled(taskID uuid.UUID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.canceledTasks[taskID]
}

func (e *Engine) cleanupTask(taskID uuid.UUID, done chan struct{}) {
	e.mu.Lock()
	delete(e.cancelFuncs, taskID)
	delete(e.canceledTasks, taskID)
	if done != nil {
		close(done)
	}
	delete(e.taskDone, taskID)
	e.mu.Unlock()
}

func acquireSem(ctx context.Context, sem chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case sem <- struct{}{}:
		return nil
	}
}

func mergeSyncStats(dst *SyncStats, src SyncStats) {
	dst.Zones += src.Zones
	dst.VPCs.Created += src.VPCs.Created
	dst.VPCs.Updated += src.VPCs.Updated
	dst.VPCs.Deleted += src.VPCs.Deleted
	dst.Subnets.Created += src.Subnets.Created
	dst.Subnets.Updated += src.Subnets.Updated
	dst.Subnets.Deleted += src.Subnets.Deleted
	dst.EIPs.Created += src.EIPs.Created
	dst.EIPs.Updated += src.EIPs.Updated
	dst.EIPs.Deleted += src.EIPs.Deleted
	dst.SecurityGroups.Created += src.SecurityGroups.Created
	dst.SecurityGroups.Updated += src.SecurityGroups.Updated
	dst.SecurityGroups.Deleted += src.SecurityGroups.Deleted
	dst.Disks.Created += src.Disks.Created
	dst.Disks.Updated += src.Disks.Updated
	dst.Disks.Deleted += src.Disks.Deleted
	dst.VMs.Created += src.VMs.Created
	dst.VMs.Updated += src.VMs.Updated
	dst.VMs.Deleted += src.VMs.Deleted
	dst.Snapshots.Created += src.Snapshots.Created
	dst.Snapshots.Updated += src.Snapshots.Updated
	dst.Snapshots.Deleted += src.Snapshots.Deleted
	dst.Images.Created += src.Images.Created
	dst.Images.Updated += src.Images.Updated
	dst.Images.Deleted += src.Images.Deleted
}

func isNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, cloudprovider.ErrNotFound) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "not found") ||
		strings.Contains(lower, "notfound") ||
		strings.Contains(lower, "invalidinstanceid.notfound")
}
