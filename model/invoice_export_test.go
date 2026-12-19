package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInvoiceExportIssuerAmounts(t *testing.T) {
	truncateTables(t)
	orders := []TopUp{
		{UserId: 767, TradeNo: "issuer-a", Money: 11, Status: common.TopUpStatusSuccess, EpayCredentials: `{"gateway_id":"a","account_name":"公账A","key":"never-export"}`},
		{UserId: 767, TradeNo: "issuer-b", Money: 30, Status: common.TopUpStatusSuccess, CheckoutVersion: 1, PaymentTotalCents: 3000, EpayCredentials: `{"gateway_id":"b","account_name":"公账B"}`},
		{UserId: 767, TradeNo: "issuer-a2", Money: 2, Status: common.TopUpStatusSuccess, EpayCredentials: `{"gateway_id":"a2","account_name":"公账A"}`},
		{UserId: 767, TradeNo: "issuer-private", Money: 3, Status: common.TopUpStatusSuccess, EpayCredentials: `{"gateway_id":"private","account_name":"private-name"}`},
		{UserId: 768, TradeNo: "issuer-other-user", Money: 4, Status: common.TopUpStatusSuccess, EpayCredentials: `{"gateway_id":"c","account_name":"other-user"}`},
	}
	require.NoError(t, DB.Create(&orders).Error)
	for _, tc := range []struct {
		name  string
		total float64
		ids   []int
		want  []InvoiceIssuerAmount
	}{
		{"split", 41, []int{orders[0].Id, orders[1].Id}, []InvoiceIssuerAmount{{"公账A", 1100}, {"公账B", 3000}}},
		{"aggregate and deduplicate", 43, []int{orders[0].Id, orders[1].Id, orders[2].Id, orders[0].Id}, []InvoiceIssuerAmount{{"公账A", 1300}, {"公账B", 3000}}},
		{"unknown and supplemental", 17, []int{orders[0].Id, orders[3].Id}, []InvoiceIssuerAmount{{"公账A", 1100}, {"-", 600}}},
		{"ownership and missing", 15, []int{orders[0].Id, orders[4].Id, -1}, []InvoiceIssuerAmount{{"公账A", 1100}, {"-", 400}}},
		{"refund allocation unknown", 35, []int{orders[0].Id, orders[1].Id}, []InvoiceIssuerAmount{{"-", 3500}}},
		{"no orders", 41, nil, []InvoiceIssuerAmount{{"-", 4100}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []*InvoiceExportItem{{UserId: 767, TotalMoney: tc.total}, {UserId: 767, TotalMoney: 11}}
			require.NoError(t, attachInvoiceIssuerAmounts(DB, items, [][]int{tc.ids, {orders[0].Id}}))
			assert.Equal(t, tc.want, items[0].IssuerAmounts)
			assert.Equal(t, []InvoiceIssuerAmount{{"公账A", 1100}}, items[1].IssuerAmounts)
			encoded, err := common.Marshal(items)
			require.NoError(t, err)
			assert.NotContains(t, string(encoded), "never-export")
		})
	}

	ticket := Ticket{UserId: 767, Type: TicketTypeInvoice, Subject: "Issuer export", Status: TicketStatusOpen}
	require.NoError(t, DB.Create(&ticket).Error)
	encodedIDs, err := common.Marshal([]int{orders[0].Id, orders[1].Id})
	require.NoError(t, err)
	invoice := TicketInvoice{TicketId: ticket.Id, UserId: 767, CompanyName: "Export company", Email: "invoice@example.test", TotalMoney: 41, TopUpOrderIds: string(encodedIDs), InvoiceStatus: InvoiceStatusPending}
	require.NoError(t, DB.Create(&invoice).Error)
	items, total, err := ListInvoicesForExport(InvoiceExportFilter{Keyword: "Export company"}, &common.PageInfo{Page: 1, PageSize: 1})
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, items, 1)
	assert.Equal(t, ticket.Id, items[0].TicketId)
	assert.Equal(t, 2, items[0].OrderCount)
	assert.Equal(t, []InvoiceIssuerAmount{{"公账A", 1100}, {"公账B", 3000}}, items[0].IssuerAmounts)
}

func TestLegacyInvoiceAmountsAtApplication(t *testing.T) {
	truncateTables(t)
	const uid = 787
	t.Cleanup(func() { require.NoError(t, DB.Where("user_id = ?", uid).Delete(&RefundOrderAllocation{}).Error) })
	orders := []TopUp{
		{UserId: uid, TradeNo: "before-refund", Money: 50, Status: common.TopUpStatusSuccess, EpayCredentials: `{"gateway_id":"a","account_name":"A"}`},
		{UserId: uid, TradeNo: "after-refund", Money: 100, Status: common.TopUpStatusSuccess, EpayCredentials: `{"gateway_id":"b","account_name":"B"}`},
	}
	require.NoError(t, DB.Create(&orders).Error)
	ticket := Ticket{UserId: uid, Type: TicketTypeInvoice, Subject: "legacy amounts", Status: TicketStatusResolved, CreatedTime: 50}
	require.NoError(t, DB.Create(&ticket).Error)
	inv := TicketInvoice{UserId: uid, TicketId: ticket.Id, TotalMoney: 148.86, InvoiceStatus: InvoiceStatusIssued, CompanyName: "Legacy amounts QA", CreatedTime: 200}
	ids := []int{orders[0].Id, orders[1].Id}
	require.NoError(t, inv.SetTopUpOrderIDs(ids))
	require.NoError(t, DB.Create(&inv).Error)
	for n, r := range []struct {
		order     int
		at, cents int64
		status    string
	}{{0, 100, 114, "committed"}, {1, 300, 3352, "committed"}, {1, 110, 200, "released"}} {
		refund := TicketRefund{UserId: uid, TicketId: 96000 + n, RefundStatus: RefundStatusRefunded, ProcessedTime: r.at}
		require.NoError(t, DB.Create(&refund).Error)
		require.NoError(t, DB.Create(&RefundOrderAllocation{UserID: uid, RefundTicketID: refund.TicketId, TopUpID: ids[r.order], RefundCents: r.cents, Status: r.status}).Error)
	}
	_, rows, err := GetTicketInvoiceDetail(ticket.Id)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, 48.86, rows[0].Money)
	assert.Equal(t, common.GetPointer(50.), rows[0].OriginalRechargeMoney)
	assert.Equal(t, 100., rows[1].Money)
	items, _, err := ListInvoicesForExport(InvoiceExportFilter{Keyword: inv.CompanyName}, &common.PageInfo{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, []InvoiceIssuerAmount{{"A", 4886}, {"B", 10000}}, items[0].IssuerAmounts)
	require.NoError(t, DB.Model(&inv).Update("total_money", 148.85).Error)
	_, rows, err = GetTicketInvoiceDetail(ticket.Id)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.True(t, rows[0].InvoiceAmountUnverified)
	assert.True(t, rows[1].InvoiceAmountUnverified)
	items, _, err = ListInvoicesForExport(InvoiceExportFilter{Keyword: inv.CompanyName}, &common.PageInfo{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, []InvoiceIssuerAmount{{"-", 14885}}, items[0].IssuerAmounts)
	assert.Equal(t, common.GetPointer(50.), rows[0].OriginalRechargeMoney)
	require.NoError(t, inv.SetTopUpOrderIDs(ids[:1]))
	require.NoError(t, DB.Model(&inv).Updates(map[string]any{"total_money": 11.37, "top_up_order_ids": inv.TopUpOrderIds}).Error)
	require.NoError(t, DB.Model(&RefundOrderAllocation{}).Where("refund_ticket_id = ?", 96000).Update("refund_cents", 3863).Error)
	_, rows, err = GetTicketInvoiceDetail(ticket.Id)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 11.37, rows[0].Money)
	assert.Equal(t, common.GetPointer(50.), rows[0].OriginalRechargeMoney)
}

func TestLegacyBonusInvoiceDetailAndExport(t *testing.T) {
	truncateTables(t)
	const uid = 789
	bonus := TopUp{UserId: uid, TradeNo: "legacy-paid_bonus", QuotaGranted: 2500000, Source: "discount_bonus", PaymentMethod: "discount_bonus", Status: common.TopUpStatusSuccess}
	paid := TopUp{UserId: uid, TradeNo: "legacy-paid", Money: 50, Status: common.TopUpStatusSuccess, EpayCredentials: `{"gateway_id":"a","account_name":"A"}`}
	require.NoError(t, DB.Create(&bonus).Error)
	require.NoError(t, DB.Create(&paid).Error)
	ticket := Ticket{UserId: uid, Type: TicketTypeInvoice, Subject: "bonus", Status: TicketStatusResolved, CreatedTime: 200}
	require.NoError(t, DB.Create(&ticket).Error)
	inv := TicketInvoice{UserId: uid, TicketId: ticket.Id, InvoiceStatus: InvoiceStatusIssued, CompanyName: "Bonus QA", CreatedTime: 200}
	require.NoError(t, inv.SetTopUpOrderIDs([]int{bonus.Id}))
	require.NoError(t, DB.Create(&inv).Error)
	_, rows, err := GetTicketInvoiceDetail(ticket.Id)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.False(t, rows[0].InvoiceAmountUnverified)
	raw, err := common.Marshal(rows[0])
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"original_recharge_money":0`)
	filter := InvoiceExportFilter{Keyword: inv.CompanyName}
	page := &common.PageInfo{Page: 1, PageSize: 10}
	assert.Nil(t, rows[0].InvoiceBonus)
	_, staff, err := GetStaffInvoiceDetail(ticket.Id)
	require.NoError(t, err)
	require.Len(t, staff, 1)
	assert.Equal(t, &InvoiceBonus{Quota: 2500000, ParentTradeNo: paid.TradeNo}, staff[0].InvoiceBonus)
	items, total, err := ListInvoicesForExport(filter, page)
	require.NoError(t, err)
	assert.Empty(t, items)
	assert.Zero(t, total)
	require.NoError(t, inv.SetTopUpOrderIDs([]int{bonus.Id, paid.Id}))
	require.NoError(t, DB.Model(&inv).Updates(map[string]any{"total_money": 50, "top_up_order_ids": inv.TopUpOrderIds}).Error)
	_, rows, err = GetTicketInvoiceDetail(ticket.Id)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.False(t, rows[1].InvoiceAmountUnverified)
	assert.Equal(t, 50., rows[1].Money)
	items, _, err = ListInvoicesForExport(filter, page)
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, 1, items[0].OrderCount)
	assert.Equal(t, []InvoiceIssuerAmount{{"A", 5000}}, items[0].IssuerAmounts)
	require.NoError(t, DB.Model(&inv).Update("total_money", 0).Error)
	_, _, err = GetTicketInvoiceDetail(ticket.Id)
	require.ErrorIs(t, err, ErrInvoiceTaxInvalid)
	items, total, err = ListInvoicesForExport(filter, page)
	require.NoError(t, err)
	assert.Empty(t, items)
	assert.Zero(t, total)
}
