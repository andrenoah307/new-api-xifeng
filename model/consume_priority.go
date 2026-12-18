package model

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/go-redis/redis/v8"
	"gorm.io/gorm"
)

const priorityKey = "consume:priority:v1"
const priorityTTL = 15 * time.Minute
const prioritySize = 50

type prioritySnapshot struct {
	Users   []int `json:"users"`
	Expires int64 `json:"expires"`
}

type consumePriority struct {
	pool                 *gorm.DB
	client               *redis.Client
	registration, wallet *DBBudget
	members              atomic.Pointer[prioritySnapshot]
	hits                 atomic.Uint64
	fallbacks            atomic.Uint64
}

var priorityLane atomic.Pointer[consumePriority]

func (p *consumePriority) includes(id int, now int64) bool {
	m := p.members.Load()
	return m != nil && m.Expires > now && id > 0 && slices.Contains(m.Users, id)
}

func (p *consumePriority) publish(ctx context.Context, logs *gorm.DB, now int64) error {
	m := prioritySnapshot{Expires: now + int64(priorityTTL/time.Second)}
	query := `SELECT user_id FROM logs WHERE created_at >= ? AND created_at < ? AND type = ? AND user_id > 0 AND quota > 0 GROUP BY user_id ORDER BY SUM(quota) DESC, user_id ASC LIMIT ?`
	if logs.Dialector.Name() == "clickhouse" {
		query += " SETTINGS max_threads=2, max_execution_time=10, max_memory_usage=268435456"
	}
	if err := logs.WithContext(ctx).Raw(query, now-86400, now, LogTypeConsume, prioritySize).Scan(&m.Users).Error; err != nil {
		return err
	}
	data, err := common.Marshal(m)
	if err != nil {
		return err
	}
	if err = p.client.Set(ctx, priorityKey, data, priorityTTL).Err(); err != nil {
		return err
	}
	p.members.Store(&m)
	return nil
}

func (p *consumePriority) load(ctx context.Context, now int64) error {
	data, err := p.client.Get(ctx, priorityKey).Bytes()
	if err != nil {
		return err
	}
	var m prioritySnapshot
	if err = common.Unmarshal(data, &m); err != nil {
		return err
	}
	if len(m.Users) > prioritySize || m.Expires <= now || m.Expires > now+int64(priorityTTL/time.Second) {
		return errors.New("invalid priority snapshot")
	}
	p.members.Store(&m)
	return nil
}

func consumePriorityLimit() int {
	public := common.GetEnvOrDefault("SQL_MAX_OPEN_CONNS", 1000)
	limit := common.GetEnvOrDefault("SQL_CONSUME_PRIORITY_CONNS", min(24, public/16))
	if limit < 2 {
		return 0
	}
	return min(64, limit)
}

// StartConsumptionPriority runs after Redis and both databases are ready.
// Each process opens at most one extra pool; no per-account SQL handles.
func StartConsumptionPriority() func() {
	noop := func() {}
	if !common.RedisEnabled || common.RDB == nil || !common.UsingLogDatabase(common.DatabaseTypeClickHouse) || common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		return noop
	}
	limit := consumePriorityLimit()
	if limit < 2 {
		return noop
	}
	pool, _, err := chooseDB("SQL_DSN", false)
	if err != nil {
		common.SysError("consumption priority pool unavailable")
		return noop
	}
	sqlDB, err := pool.DB()
	if err != nil {
		return noop
	}
	sqlDB.SetMaxOpenConns(limit)
	sqlDB.SetMaxIdleConns(min(4, limit))
	sqlDB.SetConnMaxLifetime(time.Duration(common.GetEnvOrDefault("SQL_MAX_LIFETIME", 60)) * time.Second)
	wallets := max(1, limit/3)
	p := &consumePriority{
		pool: pool, client: common.RDB,
		registration: newDBBudget(limit-wallets, min(8, max(1, (limit-wallets)/2))),
		wallet:       newDBBudget(wallets, min(4, max(1, wallets/2))),
	}
	priorityLane.Store(p)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			now := time.Now().Unix()
			refresh, stop := context.WithTimeout(ctx, 12*time.Second)
			err := p.load(refresh, now)
			if common.IsMasterNode && (err == nil || errors.Is(err, redis.Nil)) {
				if err != nil || p.members.Load().Expires <= now+600 {
					err = p.publish(refresh, LOG_DB, now)
				}
			}
			stop()
			if err != nil && ctx.Err() == nil {
				common.SysError("consumption priority refresh unavailable; using unexpired snapshot or shared pool")
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		priorityLane.Store(nil)
		cancel()
		<-done
		_ = sqlDB.Close()
	}
}

// Decide before beginning SQL. Never retry an ambiguous commit on another pool.
func acquireConsumptionDB(ctx context.Context, id int, ordinary *DBBudget) (*gorm.DB, func()) {
	if p := priorityLane.Load(); p != nil && p.includes(id, time.Now().Unix()) && ctx.Err() == nil {
		budget := p.registration
		if ordinary == walletBudget {
			budget = p.wallet
		}
		if release := budget.Try(id); release != nil {
			p.hits.Add(1)
			return p.pool, release
		}
		p.fallbacks.Add(1)
	}
	return DB, ordinary.acquire(id, ctx)
}
