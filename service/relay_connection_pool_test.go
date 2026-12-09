package service

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"gorm.io/gorm"
)

func TestManagedRelayPrefersCleartextHTTP2(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assert.Equal(t, "secret", r.Header.Get("Authorization"))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, "payload", string(body))
		_, _ = io.WriteString(w, r.Proto)
	}))
	server.Config.Protocols = new(http.Protocols)
	server.Config.Protocols.SetHTTP1(true)
	server.Config.Protocols.SetUnencryptedHTTP2(true)
	server.Start()
	defer server.Close()
	client := newManagedRelayTestClient(t, server.URL)
	for range 2 {
		req, err := http.NewRequest(http.MethodPost, server.URL, strings.NewReader("payload"))
		require.NoError(t, err)
		req.Header.Set("Authorization", "secret")
		resp, err := client.Do(req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, "HTTP/2.0", string(body))
	}
	assert.EqualValues(t, 2, calls.Load(), "protocol probe must not invoke the HTTP handler")
}

func TestTCPReservePreservesServerSettings(t *testing.T) {
	for _, frame := range [][]byte{{0, 0, 0, 4, 0, 0, 0, 0, 0}, {0, 0, 6, 4, 0, 0, 0, 0, 0}} {
		pool := newTCPReserve(relayPoolConfig{max: 1, idle: 1, h2c: true}, "test:80", make(chan struct{}, 1))
		client, server := net.Pipe()
		t.Cleanup(func() { pool.close(); client.Close(); server.Close() })
		pool.dial = func(context.Context, string, string) (net.Conn, error) { return client, nil }
		pool.maintain(context.Background())
		written := make(chan error, 1)
		go func() { _, err := server.Write(frame); written <- err }()
		conn, err := pool.DialContext(context.Background(), "tcp", pool.address)
		require.NoError(t, err)
		require.NoError(t, <-written)
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Second)))
		got := make([]byte, len(frame))
		_, err = io.ReadFull(conn, got)
		require.NoError(t, err)
		assert.Equal(t, frame, got, "health check must preserve the entire server preface")
		require.NoError(t, conn.Close())
	}
}

func TestManagedRelayUsesPrewarmedServerFirstHTTP2(t *testing.T) {
	client, peer := net.Pipe()
	tr := newManagedRelayTransport(relayPoolConfig{max: 1, idle: 1, h2c: true}, "upstream:80", make(chan struct{}, 1))
	tr.protocol.Store(2)
	tr.probeAfter.Store(1<<63 - 1)
	tr.pool.dial = func(context.Context, string, string) (net.Conn, error) { return client, nil }
	done := make(chan struct{})
	go func() {
		defer close(done)
		server := &http2.Server{}
		server.ServeConn(peer, &http2.ServeConnOpts{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read failed", 500)
				return
			}
			_, _ = w.Write(body)
		})})
	}()
	t.Cleanup(func() { tr.CloseIdleConnections(); tr.pool.close(); client.Close(); peer.Close(); <-done })
	tr.pool.maintain(context.Background())
	tr.pool.maintain(context.Background())
	httpClient := &http.Client{Transport: tr, Timeout: 2 * time.Second}
	for range 2 {
		resp, err := httpClient.Post("http://upstream:80/", "text/plain", strings.NewReader("intact body"))
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, "HTTP/2.0", resp.Proto)
		assert.Equal(t, "intact body", string(body))
	}
	assert.EqualValues(t, 1, tr.pool.dials.Load(), "reuse the prewarmed socket, do not redial")
}

func TestTCPReserveServerPrefaceValidationAndClosure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		data  []byte
		valid bool
	}{
		{"settings", []byte{0, 0, 0, 4, 0, 0, 0, 0, 0}, true},
		{"ack", []byte{0, 0, 0, 4, 1, 0, 0, 0, 0}, false},
		{"wrong frame", []byte{0, 0, 0, 7, 0, 0, 0, 0, 0}, false},
		{"wrong stream", []byte{0, 0, 0, 4, 0, 0, 0, 0, 1}, false},
		{"bad length", []byte{0, 0, 1, 4, 0, 0, 0, 0, 0}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, peer := net.Pipe()
			defer client.Close()
			defer peer.Close()
			conn := &reserveConn{Conn: client, pool: &tcpReserve{cfg: relayPoolConfig{h2c: true}}}
			done := make(chan error, 1)
			go func() { _, err := peer.Write(tc.data); done <- err }()
			assert.Equal(t, tc.valid, conn.healthy())
			require.NoError(t, <-done)
			require.NoError(t, peer.Close())
			assert.False(t, conn.healthy(), "buffered SETTINGS must not hide a closed connection")
		})
	}
}

func TestManagedRelayFallsBackBeforeSendingBody(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PRI" {
			assert.Equal(t, "*", r.RequestURI)
			assert.Empty(t, r.Header.Get("Authorization"))
			http.Error(w, "HTTP/2 unsupported", http.StatusHTTPVersionNotSupported)
			return
		}
		calls.Add(1)
		assert.Equal(t, http.MethodPost, r.Method)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, "once", string(body))
		_, _ = io.WriteString(w, r.Proto)
	}))
	defer server.Close()
	client := newManagedRelayTestClient(t, server.URL)
	resp, err := client.Post(server.URL, "text/plain", strings.NewReader("once"))
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "HTTP/1.1", string(body))
	assert.EqualValues(t, 1, calls.Load())
}

func newManagedRelayTestClient(t *testing.T, address string) *http.Client {
	t.Helper()
	u, err := url.Parse(address)
	require.NoError(t, err)
	tr := newManagedRelayTransport(relayPoolConfig{max: 4, idle: 1, h2c: true}, u.Host, make(chan struct{}, 16))
	t.Cleanup(func() { tr.pool.close(); tr.CloseIdleConnections() })
	return &http.Client{Transport: tr, Timeout: 5 * time.Second}
}

func TestManagedRelayPoolDialCancellationBaseline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pool := newTCPReserve(relayPoolConfig{max: 1}, "127.0.0.1:1", make(chan struct{}, 1))
	_, err := pool.DialContext(ctx, "tcp", pool.address)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestTCPReserveBoundsAndReuseDuringDialFailure(t *testing.T) {
	pool := newTCPReserve(relayPoolConfig{min: 2, max: 3, idle: 1}, "test:80", make(chan struct{}, 3))
	t.Cleanup(pool.close)
	var fail atomic.Bool
	pool.dial = func(context.Context, string, string) (net.Conn, error) {
		if fail.Load() {
			return nil, errors.New("dial unavailable")
		}
		client, server := net.Pipe()
		t.Cleanup(func() { _ = server.Close() })
		return client, nil
	}
	pool.maintain(context.Background())
	pool.maintain(context.Background())
	require.Equal(t, 2, pool.total)
	require.Len(t, pool.spare, 2)
	fail.Store(true)
	first, err := pool.DialContext(context.Background(), "tcp", pool.address)
	require.NoError(t, err, "use the pre-established socket without dialing")
	defer first.Close()
	second, err := pool.DialContext(context.Background(), "tcp", pool.address)
	require.NoError(t, err)
	defer second.Close()
	_, err = pool.DialContext(context.Background(), "tcp", pool.address)
	require.Error(t, err)
	assert.Equal(t, 2, pool.total, "failed dial releases its slot")
	fail.Store(false)
	pool.nextWarm = time.Time{}
	pool.maintain(context.Background())
	require.Equal(t, 3, pool.total)
	third, err := pool.DialContext(context.Background(), "tcp", pool.address)
	require.NoError(t, err)
	defer third.Close()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := pool.DialContext(ctx, "tcp", pool.address)
		result <- err
	}()
	cancel()
	require.ErrorIs(t, <-result, context.Canceled)
	assert.Equal(t, 3, pool.total)
	require.NoError(t, first.Close())
	require.NoError(t, first.Close())
	assert.Equal(t, 2, pool.total, "Close releases a slot only once")
}

func TestTCPReserveShrinkAndRetirementPreserveLeasedSocket(t *testing.T) {
	pool := newTCPReserve(relayPoolConfig{min: 3, max: 4, idle: 0}, "test:80", make(chan struct{}, 4))
	var peers []net.Conn
	pool.dial = func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		peers = append(peers, server)
		return client, nil
	}
	t.Cleanup(func() {
		pool.close()
		for _, peer := range peers {
			_ = peer.Close()
		}
	})
	for range 3 {
		pool.maintain(context.Background())
	}
	conn, err := pool.DialContext(context.Background(), "tcp", pool.address)
	require.NoError(t, err)
	defer conn.Close()
	pool.cfg.min = 1 // deterministic low-demand target, before any concurrent use
	pool.maintain(context.Background())
	assert.Equal(t, 1, pool.total)
	assert.Empty(t, pool.spare)
	pool.close()
	// Retirement closes spare sockets, not the stream already leased to HTTP.
	writeDone := make(chan error, 1)
	go func() { _, err := peers[2].Write([]byte("x")); writeDone <- err }()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Second)))
	buf := make([]byte, 1)
	_, err = io.ReadFull(conn, buf)
	require.NoError(t, err)
	require.NoError(t, <-writeDone)
	assert.Equal(t, "x", string(buf))
}

func TestRelayPoolConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name, min, max, idle, h2c string
		valid                     bool
	}{
		{"disabled", "0", "0", "0", "true", true},
		{"enabled", "2", "8", "3", "true", true},
		{"large origin", "16", "65536", "16", "true", true},
		{"min exceeds max", "9", "8", "1", "true", false},
		{"idle exceeds max", "1", "8", "9", "true", false},
		{"negative", "-1", "8", "1", "true", false},
		{"huge", "1", "999999", "1", "true", false},
		{"bad boolean", "1", "8", "1", "typo", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RELAY_TCP_MIN_CONNS", tc.min)
			t.Setenv("RELAY_TCP_MAX_CONNS", tc.max)
			t.Setenv("RELAY_TCP_IDLE_CONNS", tc.idle)
			t.Setenv("RELAY_H2C_ENABLED", tc.h2c)
			_, err := readRelayPoolConfig()
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestRelayPoolGlobalConfig(t *testing.T) {
	t.Setenv("RELAY_TCP_MIN_CONNS", "16")
	t.Setenv("RELAY_TCP_MAX_CONNS", "10000")
	t.Setenv("RELAY_TCP_IDLE_CONNS", "16")
	t.Setenv("RELAY_H2C_ENABLED", "true")
	for value, expected := range map[string]int{"": 65536, "65536": 65536, "131072": 131072, "1048576": 1048576} {
		t.Setenv("RELAY_TCP_GLOBAL_MAX_CONNS", value)
		cfg, err := readRelayPoolConfig()
		require.NoError(t, err)
		assert.Equal(t, expected, cfg.globalMax)
	}
	for _, value := range []string{"0", "-1", "9999", "1048577", "invalid"} {
		t.Setenv("RELAY_TCP_GLOBAL_MAX_CONNS", value)
		_, err := readRelayPoolConfig()
		require.Error(t, err, "global limit %q", value)
	}
}

func TestTCPReserveFailureBackoffAndGlobalBudget(t *testing.T) {
	budget := make(chan struct{}, 2)
	pool := newTCPReserve(relayPoolConfig{min: 2, max: 2}, "test:80", budget)
	t.Cleanup(pool.close)
	var calls int
	pool.dial = func(context.Context, string, string) (net.Conn, error) {
		calls++
		if calls == 1 {
			client, peer := net.Pipe()
			t.Cleanup(func() { _ = peer.Close() })
			return client, nil
		}
		return nil, errors.New("network unavailable")
	}
	pool.maintain(context.Background())
	pool.maintain(context.Background())
	pool.maintain(context.Background())
	assert.Equal(t, 2, calls, "failed background dials back off while a healthy spare remains")
	assert.Len(t, budget, 1, "failed background dial must release its global slot")
	pool.nextWarm = time.Time{}
	budget <- struct{}{}
	pool.maintain(context.Background())
	assert.Equal(t, 2, calls, "background work must honor the process budget")
	<-budget
}

func TestRelayPoolEmptyReserveBypassesSoftBackoff(t *testing.T) {
	for _, fullBudget := range []bool{false, true} {
		t.Run(strconv.FormatBool(fullBudget), func(t *testing.T) {
			cfg := relayPoolConfig{max: 2, idle: 1}
			budget := make(chan struct{}, 1)
			tr := newManagedRelayTransport(cfg, "example.test:443", budget)
			t.Cleanup(tr.pool.close)
			p := tr.pool
			p.nextWarm = time.Now().Add(time.Hour)
			p.nextSpareWarm = time.Now().Add(time.Hour)
			p.dial = func(context.Context, string, string) (net.Conn, error) {
				client, peer := net.Pipe()
				t.Cleanup(func() { _ = peer.Close() })
				return client, nil
			}
			m := &relayConnectionManager{entries: map[string]*managedRelayTransport{"https://example.test:443": tr}}
			if fullBudget {
				budget <- struct{}{}
				m.maintain(context.Background())
				assert.Empty(t, p.spare, "soft backoff bypass must not bypass hard capacity")
				assert.Zero(t, p.dials.Load())
				<-budget
			}
			m.maintain(context.Background())
			require.Len(t, p.spare, 1, "exhausted reserves must be replenished despite both cooldowns")
			assert.EqualValues(t, 1, p.dials.Load())
			conn, err := p.DialContext(context.Background(), "tcp", p.address)
			require.NoError(t, err)
			defer conn.Close()
			assert.EqualValues(t, 1, p.spareHits.Load())
		})
	}
}

func TestRelayPoolClosedReserveDuringCooldownIsReplaced(t *testing.T) {
	tr := newManagedRelayTransport(relayPoolConfig{max: 1, idle: 1}, "example.test:443", make(chan struct{}, 2))
	t.Cleanup(tr.pool.close)
	p := tr.pool
	var peer net.Conn
	p.dial = func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		peer = server
		t.Cleanup(func() { _ = server.Close() })
		return client, nil
	}
	m := &relayConnectionManager{entries: map[string]*managedRelayTransport{"https://example.test:443": tr}}
	m.maintain(context.Background())
	p.nextWarm = time.Now().Add(time.Hour)
	p.nextSpareWarm = time.Now().Add(time.Hour)
	require.NoError(t, peer.Close())
	m.maintain(context.Background())
	require.Len(t, p.spare, 1)
	assert.EqualValues(t, 2, p.dials.Load(), "cooldown must not hide a dead last spare")
	conn, err := p.DialContext(context.Background(), "tcp", p.address)
	require.NoError(t, err)
	m.maintain(context.Background())
	assert.EqualValues(t, 2, p.dials.Load(), "a leased connection occupies the origin hard limit")
	require.NoError(t, conn.Close())
	m.maintain(context.Background())
	require.Len(t, p.spare, 1)
	assert.EqualValues(t, 3, p.dials.Load(), "released capacity permits replenishment")
}

func TestManagedRelayChannelLifecycleAndOriginIsolation(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "channels.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&model.Channel{}))
	oldDB, oldCache := model.DB, common.MemoryCacheEnabled
	model.DB, common.MemoryCacheEnabled = db, false
	t.Cleanup(func() { model.DB, common.MemoryCacheEnabled = oldDB, oldCache })
	base := "http://127.0.0.1:12345/api"
	other := "http://127.0.0.1:12346/api"
	proxied := "http://127.0.0.1:12347/api"
	setting := `{"proxy":"http://127.0.0.1:10000"}`
	channels := []model.Channel{
		{Id: 1, Status: common.ChannelStatusEnabled, BaseURL: &base},
		{Id: 2, Status: common.ChannelStatusEnabled, BaseURL: &base},
		{Id: 3, Status: common.ChannelStatusManuallyDisabled, BaseURL: &other},
		{Id: 4, Status: common.ChannelStatusEnabled, BaseURL: &proxied, Setting: &setting},
	}
	require.NoError(t, db.Create(&channels).Error)
	m := &relayConnectionManager{cfg: relayPoolConfig{max: 2, idle: 1}, entries: make(map[string]*managedRelayTransport), budget: make(chan struct{}, 4)}
	m.syncChannels()
	require.Len(t, m.entries, 1, "only enabled direct origins; shared origins deduplicate")
	u, err := url.Parse(base)
	require.NoError(t, err)
	tr := m.entries[relayOrigin(u)]
	require.NotNil(t, tr)
	clientConn, peer := net.Pipe()
	defer peer.Close()
	tr.pool.dial = func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }
	conn, err := tr.pool.DialContext(context.Background(), "tcp", tr.pool.address)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, db.Model(&model.Channel{}).Where("id IN ?", []int{1, 2}).Update("status", common.ChannelStatusManuallyDisabled).Error)
	m.syncChannels()
	assert.True(t, tr.retired.Load())
	assert.Equal(t, 1, tr.pool.total, "leased socket survives channel retirement")
	require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 1).Update("status", common.ChannelStatusEnabled).Error)
	m.syncChannels()
	assert.Same(t, tr, m.entries[relayOrigin(u)], "re-enabling must not create a second origin budget")
	assert.False(t, tr.retired.Load())
	t.Cleanup(func() { tr.pool.close(); tr.CloseIdleConnections() })
}

func TestManagedRelayHTTPErrorIsNotDowngradedOrReplayed(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assert.Equal(t, 2, r.ProtoMajor)
		http.Error(w, "upstream failure", http.StatusInternalServerError)
	}))
	server.Config.Protocols = new(http.Protocols)
	server.Config.Protocols.SetUnencryptedHTTP2(true)
	server.Start()
	defer server.Close()
	client := newManagedRelayTestClient(t, server.URL)
	resp, err := client.Post(server.URL, "text/plain", strings.NewReader("charged operation"))
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	assert.EqualValues(t, 1, calls.Load())
}

func TestTCPReserveRejectsClosedSpareBeforeRequest(t *testing.T) {
	pool := newTCPReserve(relayPoolConfig{min: 1, max: 2}, "test:80", make(chan struct{}, 2))
	defer pool.close()
	client, peer := net.Pipe()
	var dials int
	pool.dial = func(context.Context, string, string) (net.Conn, error) {
		dials++
		if dials == 1 {
			return client, nil
		}
		return nil, errors.New("fresh dial failed")
	}
	pool.maintain(context.Background())
	require.NoError(t, peer.Close())
	conn, err := pool.DialContext(context.Background(), "tcp", pool.address)
	require.Error(t, err)
	assert.Nil(t, conn, "never hand the known-closed spare to a business request")
	assert.Equal(t, 2, dials)
	assert.Zero(t, pool.total)
}

func TestTCPReserveClosedSpareReplenishesWithoutBlockingDemand(t *testing.T) {
	for _, onBorrow := range []bool{false, true} {
		t.Run(strconv.FormatBool(onBorrow), func(t *testing.T) {
			pool := newTCPReserve(relayPoolConfig{min: 1, max: 3}, "test:80", make(chan struct{}, 3))
			t.Cleanup(pool.close)
			var peers []net.Conn
			pool.dial = func(context.Context, string, string) (net.Conn, error) {
				client, peer := net.Pipe()
				peers = append(peers, peer)
				t.Cleanup(func() { _ = peer.Close() })
				return client, nil
			}
			pool.maintain(context.Background())
			require.NoError(t, peers[0].Close())
			if onBorrow {
				conn, err := pool.DialContext(context.Background(), "tcp", pool.address)
				require.NoError(t, err)
				require.NoError(t, conn.Close())
			}
			before := len(peers)
			pool.maintain(context.Background())
			pool.maintain(context.Background())
			assert.Len(t, peers, before+1, "an empty reserve must be replenished despite backoff")
			assert.EqualValues(t, 1, pool.unhealthy.Load())
			conn, err := pool.DialContext(context.Background(), "tcp", pool.address)
			require.NoError(t, err, "real requests can dial during speculative warm-up backoff")
			require.NoError(t, conn.Close())
			assert.Len(t, peers, before+1)
			conn, err = pool.DialContext(context.Background(), "tcp", pool.address)
			require.NoError(t, err, "demand-driven dials must also bypass cooldown")
			require.NoError(t, conn.Close())
			assert.Len(t, peers, before+2)
			assert.Empty(t, pool.budget)
		})
	}
}

func TestTCPReserveRepeatedUnusedClosureBackoffAndRecovery(t *testing.T) {
	pool := newTCPReserve(relayPoolConfig{min: 2, max: 3}, "test:80", make(chan struct{}, 3))
	t.Cleanup(pool.close)
	var peer net.Conn
	pool.dial = func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		peer = server
		t.Cleanup(func() { _ = server.Close() })
		return client, nil
	}
	pool.maintain(context.Background()) // Keep one usable spare while replacements fail.
	for i, seconds := range []int{5, 10, 20, 40, 80, 160, 300, 300} {
		pool.nextSpareWarm = time.Time{} // Advance beyond the previous cooldown without sleeping.
		pool.maintain(context.Background())
		require.NoError(t, peer.Close())
		pool.maintain(context.Background())
		assert.Equal(t, time.Duration(seconds)*time.Second, pool.spareBackoff)
		assert.EqualValues(t, i+2, pool.dials.Load(), "a successful TCP dial alone must not reset closure backoff")
		assert.Len(t, pool.budget, 1)
	}
	pool.nextSpareWarm = time.Time{}
	pool.maintain(context.Background())
	conn, err := pool.DialContext(context.Background(), "tcp", pool.address)
	require.NoError(t, err)
	defer conn.Close()
	assert.Zero(t, pool.spareBackoff, "a usable spare restores gradual warm-up")
}

func TestTCPReserveCanceledMaintenanceDoesNotMarkSpareUnhealthy(t *testing.T) {
	pool := newTCPReserve(relayPoolConfig{min: 1, max: 2}, "test:80", make(chan struct{}, 2))
	t.Cleanup(pool.close)
	client, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	pool.dial = func(context.Context, string, string) (net.Conn, error) { return client, nil }
	pool.maintain(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pool.maintain(ctx)
	assert.Zero(t, pool.unhealthy.Load())
	conn, err := pool.DialContext(context.Background(), "tcp", pool.address)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}

func TestManagedRelayHTTPSPreservesALPN(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Proto)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := newManagedRelayTestClient(t, server.URL)
	tr := client.Transport.(*managedRelayTransport)
	tr.http1.TLSClientConfig.RootCAs = server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	resp, err := client.Get(server.URL)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "HTTP/2.0", string(body))
	assert.Zero(t, tr.protocol.Load(), "HTTPS must not perform a cleartext probe")
}

func TestManagedRelayCloseIdleKeepsActiveStreams(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(strconv.FormatBool(h2), func(t *testing.T) {
			release := make(chan struct{})
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, "first\n")
				w.(http.Flusher).Flush()
				select {
				case <-release:
					_, _ = io.WriteString(w, "last\n")
				case <-r.Context().Done():
				}
			}))
			server.Config.Protocols = new(http.Protocols)
			server.Config.Protocols.SetHTTP1(true)
			server.Config.Protocols.SetUnencryptedHTTP2(h2)
			server.Start()
			defer server.Close()
			client := newManagedRelayTestClient(t, server.URL)
			tr := client.Transport.(*managedRelayTransport)
			if !h2 {
				tr.protocol.Store(1)
				tr.probeAfter.Store(1<<63 - 1)
			}
			resp, err := client.Get(server.URL)
			require.NoError(t, err)
			defer resp.Body.Close()
			first := make([]byte, len("first\n"))
			_, err = io.ReadFull(resp.Body, first)
			require.NoError(t, err)
			tr.pool.close()
			tr.CloseIdleConnections()
			close(release)
			last, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Equal(t, "last\n", string(last))
		})
	}
}

func TestManagedRelayHTTP2MultiplexesWithinTCPMaximum(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, 2, r.ProtoMajor)
		if r.URL.Path == "/stream" {
			_, _ = io.WriteString(w, "first\n")
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		_, _ = io.WriteString(w, "second")
	}))
	server.Config.Protocols = new(http.Protocols)
	server.Config.Protocols.SetUnencryptedHTTP2(true)
	server.Start()
	defer server.Close()
	u, err := url.Parse(server.URL)
	require.NoError(t, err)
	tr := newManagedRelayTransport(relayPoolConfig{max: 1, idle: 1, h2c: true}, u.Host, make(chan struct{}, 1))
	defer func() { tr.pool.close(); tr.CloseIdleConnections() }()
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	stream, err := client.Get(server.URL + "/stream")
	require.NoError(t, err)
	defer stream.Body.Close()
	resp, err := client.Get(server.URL + "/second")
	require.NoError(t, err, "second request must share the busy HTTP/2 TCP connection")
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "second", string(body))
	close(release)
	_, err = io.ReadAll(stream.Body)
	require.NoError(t, err)
}

func TestManagedRelayClientRoutesRedirectWithoutChangingPolicy(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "target")
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer source.Close()
	m := &relayConnectionManager{entries: make(map[string]*managedRelayTransport)}
	budget := make(chan struct{}, 4)
	for _, address := range []string{source.URL, target.URL} {
		u, err := url.Parse(address)
		require.NoError(t, err)
		tr := newManagedRelayTransport(relayPoolConfig{max: 2, idle: 1}, u.Host, budget)
		m.entries[relayOrigin(u)] = tr
		t.Cleanup(func() { tr.pool.close(); tr.CloseIdleConnections() })
	}
	old := relayConnections.Swap(m)
	t.Cleanup(func() { relayConnections.Store(old) })
	var redirects int
	fallbackTransport := newRelayTransport(nil, nil)
	t.Cleanup(fallbackTransport.CloseIdleConnections)
	fallback := &http.Client{
		Transport: fallbackTransport, Timeout: 5 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error { redirects++; return nil },
	}
	req, err := http.NewRequest(http.MethodGet, source.URL, nil)
	require.NoError(t, err)
	client := ManagedRelayClient(req, fallback)
	assert.Equal(t, fallback.Timeout, client.Timeout)
	resp, err := client.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "target", string(body))
	assert.Equal(t, 1, redirects, "existing redirect policy must still execute")
	relayConnections.Store(nil)
	assert.Same(t, fallback, ManagedRelayClient(req, fallback), "disabled feature preserves client identity")
}
