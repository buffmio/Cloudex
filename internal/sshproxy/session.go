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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

const (
	// DefaultMaxSessions limits concurrent active Web SSH sessions per Cloudex instance.
	DefaultMaxSessions = 20
	// DefaultIdleTimeout disconnects inactive Web SSH sessions to prevent zombie resource leaks.
	DefaultIdleTimeout = 30 * time.Minute

	defaultKeepaliveInterval = 30 * time.Second
	defaultTerminalCols      = 80
	defaultTerminalRows      = 24
	maxTerminalDimension     = 1000
	maxWSMessageBytes        = 1 << 20 // 1 MiB
)

// ErrSessionLimitReached is returned when the concurrent SSH session cap is exceeded.
var ErrSessionLimitReached = errors.New("sshproxy: concurrent SSH session limit reached")

// SessionTicket reserves one concurrent session slot inside Manager until Release is called.
type SessionTicket struct {
	id   uuid.UUID
	mgr  *Manager
	once sync.Once
}

// Release frees the reserved concurrent session slot. Safe to call multiple times.
func (t *SessionTicket) Release() {
	if t == nil || t.mgr == nil {
		return
	}
	t.once.Do(func() {
		t.mgr.releaseSlot()
	})
}

// Manager tracks active Web SSH sessions, enforces concurrency bounds and idle timeouts,
// and coordinates graceful shutdown.
type Manager struct {
	maxSessions int
	idleTimeout time.Duration

	mu       sync.Mutex
	active   int
	closed   bool
	sessions map[uuid.UUID]context.CancelFunc
	wg       sync.WaitGroup
}

// NewManager constructs a Web SSH session Manager with configured concurrency and idle limits.
func NewManager(maxSessions int, idleTimeout time.Duration) *Manager {
	if maxSessions <= 0 {
		maxSessions = DefaultMaxSessions
	}
	if idleTimeout <= 0 {
		idleTimeout = DefaultIdleTimeout
	}
	return &Manager{
		maxSessions: maxSessions,
		idleTimeout: idleTimeout,
		sessions:    make(map[uuid.UUID]context.CancelFunc),
	}
}

// MaxSessions returns the configured concurrent SSH session cap.
func (m *Manager) MaxSessions() int {
	if m == nil {
		return DefaultMaxSessions
	}
	return m.maxSessions
}

// IdleTimeout returns the configured inactivity disconnect duration.
func (m *Manager) IdleTimeout() time.Duration {
	if m == nil {
		return DefaultIdleTimeout
	}
	return m.idleTimeout
}

// ActiveCount returns the number of currently reserved/active SSH sessions.
func (m *Manager) ActiveCount() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

// TryAcquire reserves a session slot if active count is below MaxSessions.
func (m *Manager) TryAcquire() (*SessionTicket, error) {
	if m == nil {
		return nil, errors.New("sshproxy: session manager is nil")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("sshproxy: session manager is shutting down")
	}
	if m.active >= m.maxSessions {
		return nil, ErrSessionLimitReached
	}
	m.active++
	return &SessionTicket{
		id:  uuid.New(),
		mgr: m,
	}, nil
}

func (m *Manager) releaseSlot() {
	m.mu.Lock()
	if m.active > 0 {
		m.active--
	}
	m.mu.Unlock()
}

// Shutdown cancels all active SSH sessions and waits for session goroutines to exit until ctx expires.
func (m *Manager) Shutdown(ctx context.Context) error {
	if m == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	m.mu.Lock()
	m.closed = true
	cancels := make([]context.CancelFunc, 0, len(m.sessions))
	for _, cancel := range m.sessions {
		cancels = append(cancels, cancel)
	}
	m.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ServeSession opens a PTY shell on sshClient and pumps bidirectional terminal I/O and resize
// control frames over wsConn until the session closes, idles out, or ctx/Shutdown cancels.
// Ownership of ticket and connCloser is taken by ServeSession and both are released/closed on exit.
func (m *Manager) ServeSession(
	ctx context.Context,
	ticket *SessionTicket,
	wsConn *websocket.Conn,
	sshClient *ssh.Client,
	connCloser io.Closer,
	cols, rows int,
) (closeReason string, retErr error) {
	if ticket == nil {
		var err error
		ticket, err = m.TryAcquire()
		if err != nil {
			if connCloser != nil {
				_ = connCloser.Close()
			}
			return "limit_reached", err
		}
	}
	defer ticket.Release()
	if connCloser != nil {
		defer func() { _ = connCloser.Close() }()
	}
	if wsConn == nil || sshClient == nil {
		return "invalid_args", errors.New("sshproxy: websocket connection and ssh client are required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	wsConn.SetReadLimit(maxWSMessageBytes)
	cols, rows = clampTerminalSize(cols, rows)

	sessionCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = wsConn.Close(websocket.StatusGoingAway, "server shutting down")
		return "shutdown", errors.New("sshproxy: session manager is shutting down")
	}
	m.sessions[ticket.id] = cancel
	m.wg.Add(1)
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.sessions, ticket.id)
		m.mu.Unlock()
		m.wg.Done()
	}()

	sshSess, err := sshClient.NewSession()
	if err != nil {
		return "ssh_session_error", fmt.Errorf("sshproxy: create ssh session: %w", err)
	}
	defer func() { _ = sshSess.Close() }()

	stdin, err := sshSess.StdinPipe()
	if err != nil {
		return "ssh_session_error", fmt.Errorf("sshproxy: open stdin pipe: %w", err)
	}

	activityCh := make(chan struct{}, 1)
	resetIdle := func() {
		select {
		case activityCh <- struct{}{}:
		default:
		}
	}

	wsWriter := &wsBinaryWriter{
		ctx:     sessionCtx,
		conn:    wsConn,
		onWrite: resetIdle,
	}
	sshSess.Stdout = wsWriter
	sshSess.Stderr = wsWriter

	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := sshSess.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		return "pty_error", fmt.Errorf("sshproxy: request PTY: %w", err)
	}
	if err := sshSess.Shell(); err != nil {
		return "shell_error", fmt.Errorf("sshproxy: start shell: %w", err)
	}

	var reasonMu sync.Mutex
	closeReason = "client_closed"
	setReason := func(r string) {
		reasonMu.Lock()
		if closeReason == "client_closed" {
			closeReason = r
		}
		reasonMu.Unlock()
	}

	// Monitor idle timeout and keepalive ticks.
	idleDone := make(chan struct{})
	go func() {
		defer close(idleDone)
		idleTimer := time.NewTimer(m.idleTimeout)
		defer idleTimer.Stop()

		var keepaliveC <-chan time.Time
		var keepaliveInFlight atomic.Bool
		if m.idleTimeout > defaultKeepaliveInterval {
			kaTicker := time.NewTicker(defaultKeepaliveInterval)
			defer kaTicker.Stop()
			keepaliveC = kaTicker.C
		}

		for {
			select {
			case <-sessionCtx.Done():
				return
			case <-activityCh:
				if !idleTimer.Stop() {
					select {
					case <-idleTimer.C:
					default:
					}
				}
				idleTimer.Reset(m.idleTimeout)
			case <-keepaliveC:
				if keepaliveInFlight.CompareAndSwap(false, true) {
					go func() {
						defer keepaliveInFlight.Store(false)
						_, _, _ = sshClient.SendRequest("keepalive@openssh.com", true, nil)
						pingCtx, pingCancel := context.WithTimeout(sessionCtx, 5*time.Second)
						_ = wsConn.Ping(pingCtx)
						pingCancel()
					}()
				}
			case <-idleTimer.C:
				setReason("idle_timeout")
				notifyCtx, notifyCancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = wsConn.Write(notifyCtx, websocket.MessageText, []byte(`{"type":"error","code":"SSH_IDLE_TIMEOUT","message":"session closed due to inactivity"}`))
				notifyCancel()
				cancel()
				return
			}
		}
	}()

	// Monitor remote SSH shell exit.
	shellErrCh := make(chan error, 1)
	go func() {
		err := sshSess.Wait()
		setReason("remote_exit")
		cancel()
		shellErrCh <- err
	}()

	// Pump WebSocket -> SSH stdin + JSON resize control frames.
	for {
		typ, payload, err := wsConn.Read(sessionCtx)
		if err != nil {
			break
		}
		resetIdle()

		if typ == websocket.MessageText && handleControlFrame(payload, sshSess, wsConn, sessionCtx) {
			continue
		}
		if len(payload) == 0 {
			continue
		}
		if _, err := stdin.Write(payload); err != nil {
			setReason("stdin_closed")
			break
		}
	}

	_ = stdin.Close()
	_ = sshSess.Close()
	if connCloser != nil {
		_ = connCloser.Close()
	}
	cancel()
	<-idleDone
	<-shellErrCh

	reasonMu.Lock()
	finalReason := closeReason
	reasonMu.Unlock()

	_ = wsConn.Close(websocket.StatusNormalClosure, finalReason)
	return finalReason, nil
}

type wsBinaryWriter struct {
	ctx     context.Context
	conn    *websocket.Conn
	onWrite func()
}

func (w *wsBinaryWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.onWrite != nil {
		w.onWrite()
	}
	if err := w.conn.Write(w.ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

type wsControlFrame struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

func handleControlFrame(payload []byte, sshSess *ssh.Session, wsConn *websocket.Conn, ctx context.Context) bool {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var ctrl wsControlFrame
	if err := json.Unmarshal(trimmed, &ctrl); err != nil {
		return false
	}
	switch ctrl.Type {
	case "resize":
		if ctrl.Cols > 0 && ctrl.Rows > 0 {
			cols, rows := clampTerminalSize(ctrl.Cols, ctrl.Rows)
			_ = sshSess.WindowChange(rows, cols)
		}
		return true
	case "ping":
		_ = wsConn.Write(ctx, websocket.MessageText, []byte(`{"type":"pong"}`))
		return true
	default:
		return false
	}
}

func clampTerminalSize(cols, rows int) (int, int) {
	if cols <= 0 {
		cols = defaultTerminalCols
	} else if cols > maxTerminalDimension {
		cols = maxTerminalDimension
	}
	if rows <= 0 {
		rows = defaultTerminalRows
	} else if rows > maxTerminalDimension {
		rows = maxTerminalDimension
	}
	return cols, rows
}
