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
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
	"golang.org/x/net/proxy"
)

const defaultDialTimeout = 15 * time.Second

// BastionConfig describes a managed bastion hop for ProxyJump SSH dialing.
type BastionConfig struct {
	ID              uuid.UUID
	Host            string
	Port            int
	Username        string
	Password        string
	PrivateKey      []byte
	Passphrase      []byte
	HostKeyCallback ssh.HostKeyCallback
}

// ConnectRequest defines parameters for dialing an SSH target directly or via a managed bastion,
// optionally tunneling the first TCP hop through an account-configured proxy.
type ConnectRequest struct {
	TargetHost            string
	TargetPort            int
	TargetUsername        string
	TargetPassword        string
	TargetPrivateKey      []byte
	TargetPassphrase      []byte
	TargetHostKeyCallback ssh.HostKeyCallback
	ProxyURL              string
	UseProxy              bool
	Bastion               *BastionConfig
	DialTimeout           time.Duration
}

// DialTCP opens a TCP connection to addr directly or through proxyURL (HTTP/HTTPS CONNECT or SOCKS5/SOCKS5h).
// Proxy passwords are never included in returned error strings.
func DialTCP(ctx context.Context, proxyURL string, useProxy bool, addr string) (net.Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || strings.TrimSpace(host) == "" || strings.TrimSpace(portStr) == "" {
		return nil, errors.New("sshproxy: target address must be host:port")
	}
	targetAddr := net.JoinHostPort(strings.TrimSpace(host), strings.TrimSpace(portStr))

	trimmedProxy := strings.TrimSpace(proxyURL)
	if !useProxy || trimmedProxy == "" {
		d := &net.Dialer{Timeout: defaultDialTimeout}
		return d.DialContext(ctx, "tcp", targetAddr)
	}

	parsed, err := parseProxyURL(trimmedProxy)
	if err != nil {
		return nil, err
	}

	switch strings.ToLower(parsed.Scheme) {
	case "socks5", "socks5h":
		return dialSOCKS5(ctx, parsed, targetAddr)
	case "http", "https":
		return dialHTTPConnect(ctx, parsed, targetAddr)
	default:
		return nil, fmt.Errorf("sshproxy: unsupported proxy scheme %q", parsed.Scheme)
	}
}

// DialTarget establishes an SSH client connection directly or via a managed bastion ProxyJump.
// When Bastion is non-nil, Hop 1 (Cloudex -> Bastion) respects ProxyURL/UseProxy, and Hop 2
// (Bastion -> Target) dials through the bastion SSH tunnel. Both hops enforce TOFU host key verification.
func DialTarget(ctx context.Context, req ConnectRequest) (*ssh.Client, io.Closer, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	targetHost := strings.TrimSpace(req.TargetHost)
	if targetHost == "" {
		return nil, nil, errors.New("sshproxy: target host is required")
	}
	targetPort := req.TargetPort
	if targetPort <= 0 {
		targetPort = 22
	}
	if req.TargetHostKeyCallback == nil {
		return nil, nil, errors.New("sshproxy: target host key callback is required")
	}

	timeout := req.DialTimeout
	if timeout <= 0 {
		timeout = defaultDialTimeout
	}
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	targetAuth, err := buildSSHAuthMethods(req.TargetPassword, req.TargetPrivateKey, req.TargetPassphrase)
	if err != nil {
		return nil, nil, fmt.Errorf("sshproxy: prepare target ssh auth: %w", err)
	}
	targetCfg := &ssh.ClientConfig{
		User:            strings.TrimSpace(req.TargetUsername),
		Auth:            targetAuth,
		HostKeyCallback: req.TargetHostKeyCallback,
		Timeout:         timeout,
	}
	if targetCfg.User == "" {
		return nil, nil, errors.New("sshproxy: target username is required")
	}

	targetAddr := net.JoinHostPort(targetHost, strconv.Itoa(targetPort))

	// Direct path (no bastion).
	if req.Bastion == nil {
		rawConn, err := DialTCP(dialCtx, req.ProxyURL, req.UseProxy, targetAddr)
		if err != nil {
			return nil, nil, err
		}
		client, err := sshClientFromConn(dialCtx, rawConn, targetAddr, targetCfg)
		if err != nil {
			return nil, nil, err
		}
		return client, client, nil
	}

	// Two-hop ProxyJump path via managed bastion.
	b := req.Bastion
	bHost := strings.TrimSpace(b.Host)
	if bHost == "" {
		return nil, nil, errors.New("sshproxy: bastion host is required")
	}
	bPort := b.Port
	if bPort <= 0 {
		bPort = 22
	}
	if b.HostKeyCallback == nil {
		return nil, nil, errors.New("sshproxy: bastion host key callback is required")
	}
	bUser := strings.TrimSpace(b.Username)
	if bUser == "" {
		return nil, nil, errors.New("sshproxy: bastion username is required")
	}
	bAuth, err := buildSSHAuthMethods(b.Password, b.PrivateKey, b.Passphrase)
	if err != nil {
		return nil, nil, fmt.Errorf("sshproxy: prepare bastion ssh auth: %w", err)
	}
	bCfg := &ssh.ClientConfig{
		User:            bUser,
		Auth:            bAuth,
		HostKeyCallback: b.HostKeyCallback,
		Timeout:         timeout,
	}
	bastionAddr := net.JoinHostPort(bHost, strconv.Itoa(bPort))

	bastionTCPConn, err := DialTCP(dialCtx, req.ProxyURL, req.UseProxy, bastionAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("sshproxy: dial bastion: %w", err)
	}
	bastionClient, err := sshClientFromConn(dialCtx, bastionTCPConn, bastionAddr, bCfg)
	if err != nil {
		return nil, nil, err
	}

	tunneledConn, err := bastionClient.DialContext(dialCtx, "tcp", targetAddr)
	if err != nil {
		_ = bastionClient.Close()
		return nil, nil, fmt.Errorf("sshproxy: bastion tunnel to target %s failed: %w", targetAddr, err)
	}

	targetClient, err := sshClientFromConn(dialCtx, tunneledConn, targetAddr, targetCfg)
	if err != nil {
		_ = bastionClient.Close()
		return nil, nil, err
	}

	return targetClient, multiCloser{targetClient, bastionClient}, nil
}

// SanitizeProxyURL masks any password embedded in rawProxyURL for safe logging and error messages.
func SanitizeProxyURL(rawProxyURL string) string {
	trimmed := strings.TrimSpace(rawProxyURL)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "[REDACTED]"
	}
	if parsed.User != nil {
		if _, hasPass := parsed.User.Password(); hasPass {
			parsed.User = url.UserPassword(parsed.User.Username(), "****")
		}
	}
	return parsed.String()
}

func parseProxyURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("sshproxy: invalid proxy_url")
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("sshproxy: unsupported proxy_url scheme %q", parsed.Scheme)
	}
	if strings.TrimSpace(parsed.Hostname()) == "" {
		return nil, errors.New("sshproxy: invalid proxy_url: host is required")
	}
	return parsed, nil
}

func proxyHostPort(parsed *url.URL) string {
	port := parsed.Port()
	if port == "" {
		switch strings.ToLower(parsed.Scheme) {
		case "http":
			port = "80"
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		}
	}
	return net.JoinHostPort(parsed.Hostname(), port)
}

func dialSOCKS5(ctx context.Context, parsed *url.URL, targetAddr string) (net.Conn, error) {
	var auth *proxy.Auth
	if parsed.User != nil {
		pass, _ := parsed.User.Password()
		auth = &proxy.Auth{
			User:     parsed.User.Username(),
			Password: pass,
		}
	}
	pAddr := proxyHostPort(parsed)
	d, err := proxy.SOCKS5("tcp", pAddr, auth, &net.Dialer{Timeout: defaultDialTimeout})
	if err != nil {
		return nil, sanitizeProxyError(err, parsed)
	}
	if cd, ok := d.(proxy.ContextDialer); ok {
		conn, err := cd.DialContext(ctx, "tcp", targetAddr)
		if err != nil {
			return nil, sanitizeProxyError(err, parsed)
		}
		return conn, nil
	}
	conn, err := d.Dial("tcp", targetAddr)
	if err != nil {
		return nil, sanitizeProxyError(err, parsed)
	}
	return conn, nil
}

func dialHTTPConnect(ctx context.Context, parsed *url.URL, targetAddr string) (net.Conn, error) {
	pAddr := proxyHostPort(parsed)
	netDialer := &net.Dialer{Timeout: defaultDialTimeout}

	var (
		conn net.Conn
		err  error
	)
	if strings.EqualFold(parsed.Scheme, "https") {
		tlsDialer := &tls.Dialer{
			NetDialer: netDialer,
			Config:    &tls.Config{ServerName: parsed.Hostname(), MinVersion: tls.VersionTLS12},
		}
		conn, err = tlsDialer.DialContext(ctx, "tcp", pAddr)
	} else {
		conn, err = netDialer.DialContext(ctx, "tcp", pAddr)
	}
	if err != nil {
		return nil, sanitizeProxyError(err, parsed)
	}

	applyConnDeadline(conn, ctx, defaultDialTimeout)
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer func() { _ = stopCancel() }()

	var reqBuilder strings.Builder
	reqBuilder.WriteString("CONNECT ")
	reqBuilder.WriteString(targetAddr)
	reqBuilder.WriteString(" HTTP/1.1\r\nHost: ")
	reqBuilder.WriteString(targetAddr)
	reqBuilder.WriteString("\r\n")
	if parsed.User != nil {
		pass, _ := parsed.User.Password()
		token := base64.StdEncoding.EncodeToString([]byte(parsed.User.Username() + ":" + pass))
		reqBuilder.WriteString("Proxy-Authorization: Basic ")
		reqBuilder.WriteString(token)
		reqBuilder.WriteString("\r\n")
	}
	reqBuilder.WriteString("\r\n")

	if _, err := io.WriteString(conn, reqBuilder.String()); err != nil {
		_ = conn.Close()
		return nil, sanitizeProxyError(err, parsed)
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, sanitizeProxyError(err, parsed)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("sshproxy: HTTP CONNECT proxy %s rejected tunnel with status %d", pAddr, resp.StatusCode)
	}

	if !stopCancel() {
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, context.Canceled
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, br: br}, nil
	}
	return conn, nil
}

func sshClientFromConn(ctx context.Context, conn net.Conn, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultDialTimeout
	}
	deadlineSupported := applyConnDeadline(conn, ctx, timeout) == nil
	stopCancel := context.AfterFunc(ctx, func() {
		if deadlineSupported {
			_ = conn.SetDeadline(time.Now())
			return
		}
		_ = conn.Close()
	})

	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	stopped := stopCancel()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !stopped {
		_ = c.Close()
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, context.Canceled
	}
	if deadlineSupported {
		if err := conn.SetDeadline(time.Time{}); err != nil {
			_ = c.Close()
			_ = conn.Close()
			return nil, err
		}
	}
	return ssh.NewClient(c, chans, reqs), nil
}

func buildSSHAuthMethods(password string, privateKey, passphrase []byte) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod
	if len(privateKey) > 0 {
		var (
			signer ssh.Signer
			err    error
		)
		if len(passphrase) > 0 {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(privateKey, passphrase)
		} else {
			signer, err = ssh.ParsePrivateKey(privateKey)
		}
		if err != nil {
			return nil, errors.New("invalid SSH private key or passphrase")
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}
	if password != "" {
		methods = append(methods, ssh.Password(password))
		pw := password
		methods = append(methods, ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range questions {
				answers[i] = pw
			}
			return answers, nil
		}))
	}
	if len(methods) == 0 {
		return nil, errors.New("at least one SSH authentication credential (key or password) is required")
	}
	return methods, nil
}

func applyConnDeadline(conn net.Conn, ctx context.Context, fallback time.Duration) error {
	deadline := time.Now().Add(fallback)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	return conn.SetDeadline(deadline)
}

func sanitizeProxyError(err error, parsed *url.URL) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if parsed != nil && parsed.User != nil {
		if pass, ok := parsed.User.Password(); ok && pass != "" {
			msg = strings.ReplaceAll(msg, pass, "****")
			msg = strings.ReplaceAll(msg, url.QueryEscape(pass), "****")
		}
	}
	return fmt.Errorf("sshproxy: proxy dial failed: %s", msg)
}

type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) {
	if b.br != nil && b.br.Buffered() > 0 {
		return b.br.Read(p)
	}
	b.br = nil
	return b.Conn.Read(p)
}

type multiCloser []io.Closer

func (m multiCloser) Close() error {
	var firstErr error
	for _, c := range m {
		if c == nil {
			continue
		}
		if err := c.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
