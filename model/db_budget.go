package model

import (
	"github.com/QuantumNous/new-api/common"
	"sync"
	"sync/atomic"
)

// DBBudget bounds work BEFORE it borrows from the main pool. Never acquire
// while holding a transaction. Keys only live for the duration of active work.
type DBBudget struct {
	slots    chan struct{}
	perKey   int
	mu       sync.Mutex
	keys     map[int]*dbKey
	waiting  atomic.Int64
	rejected atomic.Uint64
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
func (b *DBBudget) Try(id int) func() { return b.acquire(id, false) }

// Writes already owed to customers wait outside SQL, without dropping deltas.
func (b *DBBudget) wait(id int) func() { return b.acquire(id, true) }

func (b *DBBudget) acquire(id int, wait bool) func() {
	if wait {
		b.waiting.Add(1)
		defer b.waiting.Add(-1)
	}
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
	if key != nil {
		if wait {
			key.slots <- struct{}{}
		} else {
			select {
			case key.slots <- struct{}{}:
			default:
				releaseKey()
				b.rejected.Add(1)
				return nil
			}
		}
	}
	if wait {
		b.slots <- struct{}{}
	} else {
		select {
		case b.slots <- struct{}{}:
		default:
			if key != nil {
				<-key.slots
			}
			releaseKey()
			b.rejected.Add(1)
			return nil
		}
	}
	return func() {
		<-b.slots
		if key != nil {
			<-key.slots
		}
		releaseKey()
	}
}

type DBClassStats struct {
	Limit    int    `json:"limit"`
	PerKey   int    `json:"per_key"`
	Active   int    `json:"active"`
	Waiting  int64  `json:"waiting"`
	Rejected uint64 `json:"rejected"`
}
type DBPressure struct {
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
		out.Classes[name] = DBClassStats{Limit: cap(b.slots), PerKey: b.perKey, Active: len(b.slots), Waiting: b.waiting.Load(), Rejected: b.rejected.Load()}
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
