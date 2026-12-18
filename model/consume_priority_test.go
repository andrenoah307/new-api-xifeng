package model

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestPriorityRanksOnlyRecentConsumptionAndExpires(t *testing.T) {
	logs, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlLogs, err := logs.DB()
	require.NoError(t, err)
	defer sqlLogs.Close()
	q, server := setupLogWriteQueueTest(t)
	require.NoError(t, logs.AutoMigrate(&Log{}))
	now := time.Now().Unix()
	for _, row := range []Log{
		{UserId: 1, Type: LogTypeConsume, Quota: 40, CreatedAt: now - 10},
		{UserId: 1, Type: LogTypeConsume, Quota: 50, CreatedAt: now - 20},
		{UserId: 99, Type: LogTypeConsume, Quota: 70, CreatedAt: now - 1},
		{UserId: 98, Type: LogTypeConsume, Quota: 999, CreatedAt: now - 86401},
		{UserId: 97, Type: LogTypeError, Quota: 999, CreatedAt: now - 1},
	} {
		require.NoError(t, logs.Create(&row).Error)
	}
	p := &consumePriority{pool: DB, client: q.redis}
	require.NoError(t, p.publish(context.Background(), logs, now))
	replica := &consumePriority{pool: DB, client: q.redis}
	require.NoError(t, replica.load(context.Background(), now))
	require.Equal(t, []int{1, 99}, replica.members.Load().Users)
	require.True(t, replica.includes(1, now))
	require.False(t, replica.includes(98, now))
	require.False(t, replica.includes(97, now))
	require.False(t, replica.includes(1, now+3600))
	server.FastForward(time.Hour)
	require.Error(t, replica.load(context.Background(), now+3600))
}

func TestPriorityDoesNotDependOnPublicAdmission(t *testing.T) {
	f := newRefundFinanceFixture(t)
	// Keep the public pool's only connection borrowed throughout admission and debit.
	path := filepath.Join(t.TempDir(), "priority.db")
	pool, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	require.NoError(t, err)
	sqlPool, err := pool.DB()
	require.NoError(t, err)
	defer sqlPool.Close()
	require.NoError(t, pool.AutoMigrate(&User{}, &Option{}, &RefundLiability{}, &TicketRefund{}))
	require.NoError(t, pool.Create(&f.user).Error)
	public, err := DB.DB()
	require.NoError(t, err)
	conn, err := public.Conn(context.Background())
	require.NoError(t, err)
	defer conn.Close()
	old := priorityLane.Load()
	t.Cleanup(func() { priorityLane.Store(old) })
	p := &consumePriority{pool: pool, registration: newDBBudget(2, 1), wallet: newDBBudget(2, 1)}
	p.members.Store(&prioritySnapshot{Users: []int{f.user.Id}, Expires: time.Now().Unix() + 60})
	priorityLane.Store(p)
	oldBudget, oldWallet := registrationBudget, walletBudget
	registrationBudget, walletBudget = newDBBudget(1, 1), newDBBudget(1, 1)
	defer func() { registrationBudget, walletBudget = oldBudget, oldWallet }()
	defer registrationBudget.Try(99)()
	defer walletBudget.Try(99)()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	liability, err := BeginRefundLiabilityContext(ctx, f.user.Id, "priority")
	require.NoError(t, err)
	require.NotEmpty(t, liability.ID)
	db, release := acquireConsumptionDB(ctx, f.user.Id, walletBudget)
	require.NotNil(t, release)
	release()
	require.Same(t, pool, db)
	require.NoError(t, decreaseUserQuota(f.user.Id, 7))
	var owner User
	require.NoError(t, pool.First(&owner, f.user.Id).Error)
	require.Equal(t, f.user.Quota-7, owner.Quota)
	require.EqualValues(t, 3, MainDBPressure().Priority.Hits)
}

func TestPriorityFullFallsBackBeforeSQL(t *testing.T) {
	p := &consumePriority{pool: DB.Session(&gorm.Session{}), registration: newDBBudget(2, 1), wallet: newDBBudget(2, 1)}
	p.members.Store(&prioritySnapshot{Users: []int{1}, Expires: time.Now().Unix() + 60})
	old := priorityLane.Swap(p)
	defer priorityLane.Store(old)
	defer p.registration.Try(1)()
	db, release := acquireConsumptionDB(context.Background(), 1, registrationBudget)
	require.NotNil(t, release)
	defer release()
	require.Same(t, DB, db)
	require.EqualValues(t, 1, MainDBPressure().Priority.Fallbacks)
	db, other := acquireConsumptionDB(context.Background(), 2, registrationBudget)
	require.NotNil(t, other)
	defer other()
	require.Same(t, DB, db)
}

func TestPriorityPoolConfiguration(t *testing.T) {
	for _, tc := range []struct {
		public, override string
		want             int
	}{
		{"384", "", 24}, {"128", "", 8}, {"16", "", 0}, {"1000", "", 24}, {"384", "0", 0}, {"384", "32", 32}, {"128", "invalid", 8}, {"384", "1000", 64}, {"384", "-1", 0},
	} {
		t.Setenv("SQL_MAX_OPEN_CONNS", tc.public)
		t.Setenv("SQL_CONSUME_PRIORITY_CONNS", tc.override)
		require.Equal(t, tc.want, consumePriorityLimit(), "public=%s override=%s", tc.public, tc.override)
	}
}
