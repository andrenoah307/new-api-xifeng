package model

import (
	"context"
	"fmt"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm/logger"
)

// ConsumeRecovery is reconciliation evidence, never an instruction to debit.
// An enqueue timeout may mean the event is already in Redis or ClickHouse.
type ConsumeRecovery struct {
	EventID   string `gorm:"primaryKey;size:36"`
	RequestID string `gorm:"type:text"`
	UserID    int    `gorm:"index"`
	CreatedAt int64
	Payload   []byte `json:"-"`
}

var recoveryBudget = dbClass(64, 4, 2)

func preserveConsumeEvent(row *Log, cause error) error {
	release := recoveryBudget.Try(row.UserId)
	if release == nil || DB == nil {
		if release != nil {
			release()
		}
		return fmt.Errorf("consume recovery unavailable event=%s: %w", row.EventID, cause)
	}
	defer release()
	payload, err := common.Marshal(queuedLog{Log: *row, EventID: row.EventID, ChannelName: row.ChannelName})
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		// Keep the private serialized payload out of slow/error SQL logs.
		tx := DB.WithContext(ctx)
		tx.Logger = logger.Discard
		err = tx.Create(&ConsumeRecovery{EventID: row.EventID, RequestID: row.RequestId, UserID: row.UserId, CreatedAt: row.CreatedAt, Payload: payload}).Error
	}
	if err != nil {
		return fmt.Errorf("consume recovery failed event=%s: %v; original: %w", row.EventID, err, cause)
	}
	return fmt.Errorf("consume event retained for reconciliation event=%s: %w", row.EventID, cause)
}
