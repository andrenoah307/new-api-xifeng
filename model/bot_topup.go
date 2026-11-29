package model

import (
	"context"

	"github.com/QuantumNous/new-api/common"
)

type BotTopUpVerification struct {
	Exists bool `json:"exists"`
	Paid   bool `json:"paid"`
}

func VerifyBotTopUp(ctx context.Context, tradeNo string) (BotTopUpVerification, error) {
	var row struct {
		TradeNo string
		Status  string
	}
	result := DB.WithContext(ctx).Model(&TopUp{}).Select("trade_no", "status").Where("trade_no = ?", tradeNo).Limit(1).Find(&row)
	if result.Error != nil {
		return BotTopUpVerification{}, result.Error
	}
	// MySQL collations may ignore case or trailing spaces; require the exact order number.
	exists := result.RowsAffected == 1 && row.TradeNo == tradeNo
	return BotTopUpVerification{Exists: exists, Paid: exists && row.Status == common.TopUpStatusSuccess}, nil
}
