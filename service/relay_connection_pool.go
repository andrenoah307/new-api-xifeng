package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/google/uuid"
	"golang.org/x/net/http2"
	"golang.org/x/net/idna"
)

type relayPoolConfig struct {
	min, max, idle int
	globalMax      int
	h2c            bool
}

func readRelayPoolConfig() (relayPoolConfig, error) {
	cfg := relayPoolConfig{globalMax: 65536}
	for name, dst := range map[string]*int{
		"RELAY_TCP_MIN_CONNS":        &cfg.min,
		"RELAY_TCP_MAX_CONNS":        &cfg.max,
		"RELAY_TCP_IDLE_CONNS":       &cfg.idle,
		"RELAY_TCP_GLOBAL_MAX_CONNS": &cfg.globalMax,
	} {
		if raw := os.Getenv(name); raw != "" {
			n, err := strconv.Atoi(raw)
			lower, upper := 0, 1024
			if name == "RELAY_TCP_MAX_CONNS" {
				upper = 65536
			} else if name == "RELAY_TCP_GLOBAL_MAX_CONNS" {
				lower, upper = 1, 1048576
			}
			if err != nil || n < lower || n > upper {
				return cfg, fmt.Errorf("%s must be between %d and %d", name, lower, upper)
			}
			*dst = n
		}
	}
	if cfg.min > cfg.max || cfg.idle > cfg.max {
		return cfg, errors.New("RELAY_TCP_MIN_CONNS and RELAY_TCP_IDLE_CONNS must not exceed RELAY_TCP_MAX_CONNS")
	}
	if cfg.max > cfg.globalMax {
		return cfg, errors.New("RELAY_TCP_MAX_CONNS must not exceed RELAY_TCP_GLOBAL_MAX_CONNS")
	}
	cfg.h2c = true
	if raw := os.Getenv("RELAY_H2C_ENABLED"); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return cfg, errors.New("RELAY_H2C_ENABLED must be a boolean")
		}
		cfg.h2c = value
	}
	return cfg, nil
}

// tcpReserve owns only never-used connections. Once handed to Transport, a
// connection is counted until Close, but is never returned to the raw reserve.
type tcpReserve struct {
	mu                  sync.Mutex
	cfg                 relayPoolConfig
	address             string
	total               int // includes in-progress dials, reserved and Transport-owned sockets
	spare               []*reserveConn
	changed             chan struct{}
	closed              bool
	nextWarm            time.Time
	backoff             time.Duration
	spareBackoff        time.Duration
	nextSpareWarm       time.Time
	lastUnhealthyReason string
	lastUnhealthyAge    time.Duration
	budget              chan struct{}
	dial                func(context.Context, string, string) (net.Conn, error)
	dialing             atomic.Int64
	waiters             atomic.Int64
	dials               atomic.Uint64
	dialErrors          atomic.Uint64
	spareHits           atomic.Uint64
	unhealthy           atomic.Uint64
}

type reserveConn struct {
	net.Conn
	pool      *tcpReserve
	once      sync.Once
	preface   []byte
	createdAt time.Time
	rejection string
}

func (c *reserveConn) Read(b []byte) (int, error) {
	if len(c.preface) > 0 {
		n := copy(b, c.preface)
		c.preface = c.preface[n:]
		return n, nil
	}
	return c.Conn.Read(b)
}

func (c *reserveConn) Close() error {
	var err error
	c.once.Do(func() {
		err = c.Conn.Close()
		c.pool.release()
	})
	return err
}

// Some h2c servers send SETTINGS before the client preface. Buffer early bytes
// for Transport, with a fixed bound, while continuing to detect EOF/RST.
func (c *reserveConn) healthy() bool {
	const maxEarlyBytes = 32 << 10
	c.rejection = "early_data_limit"
	if len(c.preface) >= maxEarlyBytes {
		return false
	}
	c.rejection = "deadline_error"
	if err := c.SetReadDeadline(time.Now().Add(time.Millisecond)); err != nil {
		return false
	}
	var peek [512]byte
	n, err := c.Conn.Read(peek[:min(len(peek), maxEarlyBytes-len(c.preface))])
	c.preface = append(c.preface, peek[:n]...)
	resetErr := c.SetReadDeadline(time.Time{})
	var timeout net.Error
	if resetErr != nil {
		return false
	}
	if err != nil && !(errors.As(err, &timeout) && timeout.Timeout()) {
		c.rejection = "read_error"
		if errors.Is(err, io.EOF) {
			c.rejection = "peer_eof"
		}
		return false
	}
	c.rejection = "unexpected_early_data"
	if len(c.preface) == 0 {
		return true
	}
	if !c.pool.cfg.h2c {
		return false
	}
	if len(c.preface) < 9 {
		return true // A fragmented header stays bounded and is validated on completion.
	}
	h := c.preface
	length := int(h[0])<<16 | int(h[1])<<8 | int(h[2])
	return length <= 16384 && length%6 == 0 && h[3] == 4 && h[4]&1 == 0 &&
		h[5]&0x7f == 0 && h[6] == 0 && h[7] == 0 && h[8] == 0
}

func newTCPReserve(cfg relayPoolConfig, address string, budget chan struct{}) *tcpReserve {
	dialer := &net.Dialer{Timeout: relayDialTimeout, KeepAliveConfig: net.KeepAliveConfig{
		Enable: true, Idle: 30 * time.Second, Interval: 10 * time.Second, Count: 3,
	}}
	return &tcpReserve{cfg: cfg, address: address, changed: make(chan struct{}), budget: budget, dial: dialer.DialContext}
}

func (p *tcpReserve) notifyLocked() {
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *tcpReserve) release() {
	<-p.budget
	p.mu.Lock()
	p.total--
	p.notifyLocked()
	p.mu.Unlock()
}

func (p *tcpReserve) connect(ctx context.Context) (*reserveConn, error) {
	p.dialing.Add(1)
	defer p.dialing.Add(-1)
	p.dials.Add(1)
	conn, err := p.dial(ctx, "tcp", p.address)
	if err != nil {
		p.dialErrors.Add(1)
		p.release()
		p.mu.Lock()
		p.backoff = min(60*time.Second, max(5*time.Second, 2*p.backoff))
		p.nextWarm = time.Now().Add(p.backoff)
		p.mu.Unlock()
		return nil, err
	}
	return &reserveConn{Conn: conn, pool: p, createdAt: time.Now()}, nil
}

// TCP connect success does not mean the peer will retain an unused socket.
// Back off speculative replacements independently from request-driven dials.
func (p *tcpReserve) rejectSpare(conn *reserveConn) {
	p.unhealthy.Add(1)
	now := time.Now()
	p.mu.Lock()
	p.lastUnhealthyReason = conn.rejection
	p.lastUnhealthyAge = max(0, now.Sub(conn.createdAt))
	if !now.Before(p.nextSpareWarm) {
		p.spareBackoff = min(5*time.Minute, max(5*time.Second, 2*p.spareBackoff))
		p.nextSpareWarm = now.Add(p.spareBackoff)
	}
	p.mu.Unlock()
	_ = conn.Close()
}

func (p *tcpReserve) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if !strings.EqualFold(address, p.address) || (network != "tcp" && network != "tcp4" && network != "tcp6") {
		return nil, errors.New("relay connection pool destination mismatch")
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, net.ErrClosed
		}
		if n := len(p.spare); n > 0 {
			conn := p.spare[n-1]
			p.spare = p.spare[:n-1]
			p.mu.Unlock()
			if !conn.healthy() {
				p.rejectSpare(conn)
				continue
			}
			p.spareHits.Add(1)
			p.mu.Lock()
			p.spareBackoff = 0
			p.mu.Unlock()
			return conn, nil
		}
		if p.total < p.cfg.max {
			select {
			case p.budget <- struct{}{}:
				p.total++
				p.mu.Unlock()
				return p.connect(ctx)
			default:
			}
		}
		changed := p.changed
		p.mu.Unlock()
		p.waiters.Add(1)
		// The short timer also observes global capacity released by other origins.
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			p.waiters.Add(-1)
			return nil, ctx.Err()
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
		p.waiters.Add(-1)
	}
}

// maintain makes at most one speculative dial per tick. Failure backs off
// while a spare remains; an empty reserve always attempts replenishment.
// It never drains or closes a connection already handed to HTTP Transport.
func (p *tcpReserve) maintain(ctx context.Context) {
	p.mu.Lock()
	checking := p.spare
	p.spare = nil
	p.mu.Unlock()
	var healthy []*reserveConn
	for _, conn := range checking {
		if ctx.Err() != nil || conn.healthy() {
			healthy = append(healthy, conn)
		} else {
			p.rejectSpare(conn)
		}
	}
	p.mu.Lock()
	p.spare = append(p.spare, healthy...)
	leased := p.total - len(p.spare)
	target := min(p.cfg.max-leased, max(p.cfg.idle, p.cfg.min-leased))
	var discard []*reserveConn
	kept := p.spare[:0]
	for _, conn := range p.spare {
		if p.closed || len(kept) >= target {
			discard = append(discard, conn)
		} else {
			kept = append(kept, conn)
		}
	}
	p.spare = kept
	p.mu.Unlock()
	for _, conn := range discard {
		_ = conn.Close()
	}
	p.mu.Lock()
	backingOff := len(p.spare) > 0 && (time.Now().Before(p.nextWarm) || time.Now().Before(p.nextSpareWarm))
	if ctx.Err() != nil || p.closed || len(p.spare) >= target || p.total >= p.cfg.max || backingOff {
		p.mu.Unlock()
		return
	}
	select {
	case p.budget <- struct{}{}:
		p.total++
	default:
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	dialCtx, cancel := context.WithTimeout(ctx, relayDialTimeout)
	conn, err := p.connect(dialCtx)
	cancel()
	p.mu.Lock()
	if err != nil {
		p.mu.Unlock()
		return
	}
	p.backoff = 0
	if p.closed {
		p.mu.Unlock()
		_ = conn.Close()
		return
	}
	p.spare = append(p.spare, conn)
	p.notifyLocked()
	p.mu.Unlock()
}

func (p *tcpReserve) close() {
	p.mu.Lock()
	p.closed = true
	spare := p.spare
	p.spare = nil
	p.notifyLocked()
	p.mu.Unlock()
	for _, conn := range spare {
		_ = conn.Close()
	}
}

type managedRelayTransport struct {
	pool       *tcpReserve
	http1      *http.Transport
	http2      *http.Transport
	probeGate  chan struct{}
	protocol   atomic.Int32 // 0 unknown, 1 HTTP/1.1, 2 h2c
	probeAfter atomic.Int64
	retired    atomic.Bool
	cleartext  bool
	requests   atomic.Uint64
	reused     atomic.Uint64
}

func newManagedRelayTransport(cfg relayPoolConfig, address string, budget chan struct{}) *managedRelayTransport {
	pool := newTCPReserve(cfg, address, budget)
	base := newRelayTransport(nil, pool.DialContext)
	if base.TLSClientConfig != nil {
		base.TLSClientConfig = base.TLSClientConfig.Clone()
	}
	base.MaxConnsPerHost = cfg.max
	base.MaxIdleConns = cfg.max
	base.MaxIdleConnsPerHost = max(1, cfg.idle)
	// A finite timeout is required for shrink even if the legacy pool is unlimited.
	base.IdleConnTimeout = 30 * time.Second
	base.HTTP2 = &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 10 * time.Second}
	h2c := base.Clone()
	h2c.Protocols = new(http.Protocols)
	h2c.Protocols.SetUnencryptedHTTP2(true)
	tr := &managedRelayTransport{pool: pool, http1: base, http2: h2c, probeGate: make(chan struct{}, 1)}
	if !cfg.h2c {
		tr.protocol.Store(1)
		tr.probeAfter.Store(1<<63 - 1)
	}
	return tr
}

// Probe uses only the HTTP/2 connection preface and SETTINGS. No HEADERS,
// Authorization, URL path or business body is sent, so fallback cannot replay a
// model request. A later business failure is never retried as HTTP/1 here.
// An HTTP/1 server may interpret the preface as an unauthenticated PRI * request.
func (t *managedRelayTransport) probe(ctx context.Context) error {
	if t.protocol.Load() != 0 && time.Now().Unix() < t.probeAfter.Load() {
		return nil
	}
	select {
	case t.probeGate <- struct{}{}:
		defer func() { <-t.probeGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if t.protocol.Load() != 0 && time.Now().Unix() < t.probeAfter.Load() {
		return nil
	}
	// A capability refresh must not starve established HTTP/1 connections at the
	// ceiling. It can wait for the next refresh interval instead.
	if t.protocol.Load() == 1 {
		t.pool.mu.Lock()
		full := t.pool.total >= t.pool.cfg.max && len(t.pool.spare) == 0
		t.pool.mu.Unlock()
		if full {
			t.probeAfter.Store(time.Now().Add(time.Minute).Unix())
			return nil
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := t.pool.DialContext(probeCtx, "tcp", t.pool.address)
	if err != nil {
		if ctx.Err() == nil && t.protocol.Load() == 1 {
			t.probeAfter.Store(time.Now().Add(time.Minute).Unix())
			return nil
		}
		return err
	}
	defer conn.Close()
	deadline, _ := probeCtx.Deadline()
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(probeCtx, func() { _ = conn.Close() })
	defer stop()
	_, err = conn.Write([]byte(http2.ClientPreface))
	framer := http2.NewFramer(conn, conn)
	framer.SetMaxReadFrameSize(16 << 10)
	if err == nil {
		err = framer.WriteSettings()
	}
	supported := false
	if err == nil {
		frame, readErr := framer.ReadFrame()
		if settings, ok := frame.(*http2.SettingsFrame); readErr == nil && ok && !settings.IsAck() {
			supported = true
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if supported {
		t.http1.CloseIdleConnections()
		t.protocol.Store(2)
		// Positive capabilities remain stable for the lifetime of this origin.
		t.probeAfter.Store(1<<63 - 1)
	} else {
		t.protocol.Store(1)
		t.probeAfter.Store(time.Now().Add(10 * time.Minute).Unix())
	}
	return nil
}

func (t *managedRelayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests.Add(1)
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if info.Reused {
			t.reused.Add(1)
		}
	}}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	if req.URL.Scheme == "http" {
		if err := t.probe(req.Context()); err != nil {
			return nil, err
		}
		if t.protocol.Load() == 2 {
			return t.http2.RoundTrip(req)
		}
	}
	return t.http1.RoundTrip(req)
}

func (t *managedRelayTransport) CloseIdleConnections() {
	t.http1.CloseIdleConnections()
	t.http2.CloseIdleConnections()
}

type relayConnectionManager struct {
	mu       sync.RWMutex
	entries  map[string]*managedRelayTransport
	cfg      relayPoolConfig
	budget   chan struct{}
	instance string
}

var relayConnections atomic.Pointer[relayConnectionManager]

// StartRelayConnectionManager must run after channel-cache initialization.
// Only operator-configured, enabled direct HTTP(S) origins are registered.
func StartRelayConnectionManager() (func(), error) {
	cfg, err := readRelayPoolConfig()
	if err != nil {
		return nil, err
	}
	if cfg.max == 0 {
		return func() {}, nil
	}
	m := &relayConnectionManager{entries: make(map[string]*managedRelayTransport), cfg: cfg, budget: make(chan struct{}, cfg.globalMax), instance: uuid.NewString()}
	ctx, cancel := context.WithCancel(context.Background())
	m.syncChannels()
	relayConnections.Store(m)
	metricsDone := make(chan struct{})
	go func() {
		defer close(metricsDone)
		m.collectMetrics(ctx)
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.maintain(ctx)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		cycle := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cycle++
				if cycle%6 == 0 {
					m.syncChannels()
				}
				m.maintain(ctx)
			}
		}
	}()
	return func() {
		relayConnections.CompareAndSwap(m, nil)
		cancel()
		<-done
		<-metricsDone
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, tr := range m.entries {
			tr.pool.close()
			tr.CloseIdleConnections()
		}
	}, nil
}

func (m *relayConnectionManager) syncChannels() {
	channels, err := model.PressureCoolingChannels()
	if err != nil {
		common.SysError("relay connection pool: channel snapshot unavailable")
		return
	}
	origins := make(map[string]string)
	for _, ch := range channels {
		if ch.GetSetting().Proxy != "" {
			continue
		}
		baseURL := ""
		if ch.BaseURL != nil {
			baseURL = *ch.BaseURL
		}
		if baseURL == "" && ch.Type >= 0 && ch.Type < len(constant.ChannelBaseURLs) {
			baseURL = constant.ChannelBaseURLs[ch.Type]
		}
		u, err := url.Parse(baseURL)
		if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		proxyURL, err := http.ProxyFromEnvironment(&http.Request{URL: u})
		if err != nil || proxyURL != nil {
			continue
		}
		origin := relayOrigin(u)
		if origin == "" {
			continue
		}
		endpoint, err := url.Parse(origin)
		if err != nil {
			continue
		}
		origins[origin] = endpoint.Host
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, tr := range m.entries {
		if _, ok := origins[key]; !ok {
			if !tr.retired.Swap(true) {
				tr.pool.close()
				tr.CloseIdleConnections()
			}
			tr.pool.mu.Lock()
			empty := tr.pool.total == 0
			tr.pool.mu.Unlock()
			if empty {
				delete(m.entries, key)
			}
		}
	}
	for key, address := range origins {
		if m.entries[key] == nil {
			tr := newManagedRelayTransport(m.cfg, address, m.budget)
			tr.cleartext = strings.HasPrefix(key, "http://")
			m.entries[key] = tr
		} else if tr := m.entries[key]; tr.retired.Swap(false) {
			// Re-enable the same budget while old streams finish; a fresh pool
			// would otherwise temporarily double this origin's maximum.
			tr.pool.mu.Lock()
			tr.pool.closed = false
			tr.pool.notifyLocked()
			tr.pool.mu.Unlock()
		}
	}
}

func relayOrigin(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) == nil {
		ascii, err := idna.Lookup.ToASCII(host)
		if err != nil {
			return ""
		}
		host = ascii
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port)
}

func (m *relayConnectionManager) maintain(ctx context.Context) {
	m.mu.RLock()
	entries := make([]*managedRelayTransport, 0, len(m.entries))
	for _, tr := range m.entries {
		if !tr.retired.Load() {
			entries = append(entries, tr)
		}
	}
	m.mu.RUnlock()
	// At most eight simultaneous background dials, independent of channel count.
	workers := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, tr := range entries {
		select {
		case workers <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
		go func(tr *managedRelayTransport) {
			defer wg.Done()
			defer func() { <-workers }()
			tr.pool.mu.Lock()
			backingOff := len(tr.pool.spare) > 0 && time.Now().Before(tr.pool.nextWarm)
			tr.pool.mu.Unlock()
			if backingOff {
				// A recorded spare may have closed since the last tick. Check it
				// before letting cooldown suppress empty-reserve replenishment.
				tr.pool.maintain(ctx)
				return
			}
			if tr.cleartext && tr.pool.cfg.h2c {
				if err := tr.probe(ctx); err != nil {
					return
				}
			}
			tr.pool.maintain(ctx)
		}(tr)
	}
	wg.Wait()
}

// ManagedRelayClient preserves the existing timeout and redirect policy. Media
// fetchers and provider SDK clients do not enter this relay-only path.
func ManagedRelayClient(req *http.Request, fallback *http.Client) *http.Client {
	m := relayConnections.Load()
	if m == nil || fallback == nil || req.URL == nil {
		return fallback
	}
	m.mu.RLock()
	tr := m.entries[relayOrigin(req.URL)]
	m.mu.RUnlock()
	if tr == nil || tr.retired.Load() {
		return fallback
	}
	client := *fallback
	// Redirects must reselect the destination; never dial a different host through
	// the original origin's reserve or bypass the existing redirect validation.
	client.Transport = &managedRelayRouter{manager: m, fallback: fallback.Transport}
	return &client
}

type managedRelayRouter struct {
	manager  *relayConnectionManager
	fallback http.RoundTripper
}

func (r *managedRelayRouter) RoundTrip(req *http.Request) (*http.Response, error) {
	r.manager.mu.RLock()
	tr := r.manager.entries[relayOrigin(req.URL)]
	r.manager.mu.RUnlock()
	if tr != nil && !tr.retired.Load() {
		return tr.RoundTrip(req)
	}
	if r.fallback == nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	return r.fallback.RoundTrip(req)
}
