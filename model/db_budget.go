package model

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// DBBudget bounds work BEFORE it borrows from the main pool. Never acquire
// while holding a transaction. Keys only live for the duration of active work.
type DBBudget struct {
	slots       chan struct{}
	perKey      int
	mu          sync.Mutex
	keys        map[int]*dbKey
	waiting     atomic.Int64
	rejected    atomic.Uint64
	timedOut    atomic.Uint64
	canceled    atomic.Uint64
	queued      atomic.Uint64
	waitMicros  atomic.Uint64
	failures    atomic.Uint64
	waitBuckets [6]atomic.Uint64
}
type dbKey struct {
	slots chan struct{}
	refs  int
}

func newDBBudget(total, perKey int) *DBBudget {
	return &DBBudget{slots: make(chan struct{}, total), perKey: perKey, keys: make(map[int]*dbKey)}
}

func dbClass(divisor, ceiling, perKey int) *DBBudget {
	pool := common.GetEnvOrDefault("SQL_MAX_OPEN_CONNS", 1000)
	if pool <= 0 {
		pool = 1000
	}
	n := min(ceiling, max(1, pool/divisor))
	return newDBBudget(n, min(perKey, max(1, n/2)))
}

var (
	AuthDBBudget       = dbClass(16, 32, 1)
	QueryDBBudget      = dbClass(8, 96, 8)
	registrationBudget = dbClass(4, 192, 16)
	walletBudget       = dbClass(8, 96, 8)
	tokenBudget        = dbClass(8, 96, 8)
	usageBudget        = dbClass(16, 48, 4)
)

// Try is for work that can still be refused before side effects. Zero
// keys share only the class limit (anonymous requests).
func (b *DBBudget) Try(id int) func() { return b.acquire(id, nil) }

// Already owed writes wait outside SQL, independent of client cancellation.
func (b *DBBudget) wait(id int) func() { return b.acquire(id, context.Background()) }

// nil context: immediate admission only. A cancellable context is used only
// for registration; a background context never abandons an owed write.
func (b *DBBudget) acquire(id int, ctx context.Context) func() {
	var key *dbKey
	if id != 0 {
		b.mu.Lock()
		key = b.keys[id]
		if key == nil {
			key = &dbKey{slots: make(chan struct{}, b.perKey)}
			b.keys[id] = key
		}
		key.refs++
		b.mu.Unlock()
	}
	releaseKey := func() {
		if key == nil {
			return
		}
		b.mu.Lock()
		key.refs--
		if key.refs == 0 {
			delete(b.keys, id)
		}
		b.mu.Unlock()
	}
	var started time.Time
	take := func(slots chan struct{}) bool {
		select {
		case slots <- struct{}{}:
			return true
		default:
		}
		if ctx == nil {
			return false
		}
		if started.IsZero() {
			b.waiting.Add(1)
			started = time.Now()
		}
		select {
		case slots <- struct{}{}:
			return true
		case <-ctx.Done():
			return false
		}
	}
	// Always take the account permit first: a blocked tenant cannot reserve
	// global capacity while waiting for its own slot.
	hasKey := key == nil || take(key.slots)
	admitted := hasKey && take(b.slots)
	if !started.IsZero() {
		b.waiting.Add(-1)
		elapsed := time.Since(started)
		b.queued.Add(1)
		b.waitMicros.Add(uint64(elapsed.Microseconds()))
		bucket := 0
		for _, ms := range [...]int{1, 10, 50, 100, 500} {
			if elapsed <= time.Duration(ms)*time.Millisecond {
				break
			}
			bucket++
		}
		b.waitBuckets[bucket].Add(1)
	}
	release := func() {
		if admitted {
			<-b.slots
		}
		if key != nil && hasKey {
			<-key.slots
		}
		releaseKey()
	}
	if !admitted || (ctx != nil && ctx.Err() != nil) {
		release()
		if ctx == nil {
			b.rejected.Add(1)
		} else {
			switch ctx.Err() {
			case context.DeadlineExceeded:
				b.timedOut.Add(1)
			case context.Canceled:
				b.canceled.Add(1)
			}
		}
		return nil
	}
	return release
}

type DBClassStats struct {
	TimedOut   uint64 `json:"timed_out"`
	Canceled   uint64 `json:"canceled"`
	Queued     uint64 `json:"queued"`
	WaitMicros uint64 `json:"queue_wait_us"`
	Failures   uint64 `json:"failures"`
	// Non-cumulative counts: <=1, <=10, <=50, <=100, <=500, >500 ms.
	WaitBuckets [6]uint64 `json:"queue_wait_buckets_ms"`
	Limit       int       `json:"limit"`
	PerKey      int       `json:"per_key"`
	Active      int       `json:"active"`
	Waiting     int64     `json:"waiting"`
	Rejected    uint64    `json:"rejected"`
}
type PriorityPressure struct {
	MaxOpen            int    `json:"max_open"`
	Open               int    `json:"open"`
	InUse              int    `json:"in_use"`
	Members            int    `json:"members"`
	Expires            int64  `json:"expires"`
	Hits               uint64 `json:"hits"`
	Fallbacks          uint64 `json:"fallbacks"`
	RegistrationActive int    `json:"registration_active"`
	WalletActive       int    `json:"wallet_active"`
}

type DBPressure struct {
	Priority   *PriorityPressure       `json:"priority,omitempty"`
	MaxOpen    int                     `json:"max_open"`
	Open       int                     `json:"open"`
	InUse      int                     `json:"in_use"`
	Idle       int                     `json:"idle"`
	WaitCount  int64                   `json:"wait_count"`
	WaitMillis int64                   `json:"wait_ms"`
	Classes    map[string]DBClassStats `json:"classes"`
}

// MainDBPressure does not borrow a connection or expose account identifiers.
func MainDBPressure() DBPressure {
	out := DBPressure{Classes: make(map[string]DBClassStats)}
	for name, b := range map[string]*DBBudget{"auth": AuthDBBudget, "query": QueryDBBudget, "registration": registrationBudget, "wallet": walletBudget, "token": tokenBudget, "usage": usageBudget, "recovery": recoveryBudget} {
		stats := DBClassStats{
			Limit: cap(b.slots), PerKey: b.perKey, Active: len(b.slots), Waiting: b.waiting.Load(), Rejected: b.rejected.Load(),
			TimedOut: b.timedOut.Load(), Canceled: b.canceled.Load(), Queued: b.queued.Load(), WaitMicros: b.waitMicros.Load(), Failures: b.failures.Load(),
		}
		for i := range b.waitBuckets {
			stats.WaitBuckets[i] = b.waitBuckets[i].Load()
		}
		out.Classes[name] = stats
	}
	if p := priorityLane.Load(); p != nil {
		stats := &PriorityPressure{Hits: p.hits.Load(), Fallbacks: p.fallbacks.Load(), RegistrationActive: len(p.registration.slots), WalletActive: len(p.wallet.slots)}
		if m := p.members.Load(); m != nil && m.Expires > time.Now().Unix() {
			stats.Members = len(m.Users)
			stats.Expires = m.Expires
		}
		if pool, err := p.pool.DB(); err == nil {
			st := pool.Stats()
			stats.MaxOpen = st.MaxOpenConnections
			stats.Open = st.OpenConnections
			stats.InUse = st.InUse
		}
		out.Priority = stats
	}
	if DB != nil {
		if sqlDB, err := DB.DB(); err == nil {
			s := sqlDB.Stats()
			out.MaxOpen = s.MaxOpenConnections
			out.Open = s.OpenConnections
			out.InUse = s.InUse
			out.Idle = s.Idle
			out.WaitCount = s.WaitCount
			out.WaitMillis = s.WaitDuration.Milliseconds()
		}
	}
	return out
}
