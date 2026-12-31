package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetAllTopUpsWithUsernameFiltersByPaymentMethod(t *testing.T) {
	tradeNos := []string{"payment-method-filter-alipay", "payment-method-filter-stripe"}
	t.Cleanup(func() {
		require.NoError(t, DB.Where("trade_no IN ?", tradeNos).Delete(&TopUp{}).Error)
	})

	for i, method := range []string{"alipay", PaymentMethodStripe} {
		require.NoError(t, DB.Create(&TopUp{
			UserId:        99001,
			TradeNo:       tradeNos[i],
			PaymentMethod: method,
			Money:         10,
			Status:        "success",
			CreateTime:    1,
		}).Error)
	}

	items, total, err := GetAllTopUpsWithUsername(
		TopUpFilter{PaymentMethod: PaymentMethodStripe},
		&common.PageInfo{Page: 1, PageSize: 10},
	)
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, items, 1)
	assert.Equal(t, PaymentMethodStripe, items[0].PaymentMethod)
}
