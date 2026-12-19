package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAmountInvoiceGrossSplit(t *testing.T) {
	truncateTables(t)
	user := insertInvoiceTicketUser(t, 985011)
	order := TopUp{UserId: user.Id, TradeNo: "amount-gross", Money: 500, Status: common.TopUpStatusSuccess, CheckoutVersion: 1, InvoiceType: "ordinary", PaymentTotalCents: 50000, InvoiceNetCents: 47000, InvoiceTaxCents: 3000, PaymentProvider: PaymentProviderEpay}
	require.NoError(t, DB.Create(&order).Error)
	p := createInvoiceTicketParams(user, nil)
	p.InvoiceType = "ordinary"
	p.AmountCents = 20000
	first, invoice, _, _, err := CreateInvoiceTicket(p)
	require.NoError(t, err)
	assert.Equal(t, 200., invoice.TotalMoney)
	assert.Nil(t, invoice.TaxCharge)
	p.AmountCents = 30001
	_, _, _, _, err = CreateInvoiceTicket(p)
	require.Error(t, err)
	orders, err := GetEligibleInvoiceOrders(user.Id, "ordinary")
	require.NoError(t, err)
	require.Len(t, orders, 1)
	assert.Equal(t, 300., orders[0].Money)
	ids := []int{order.Id}
	quote, err := QuoteInvoiceTax(DB, user.Id, ids, "ordinary")
	require.NoError(t, err)
	assert.EqualValues(t, 30000, quote.TotalCents)
	assert.EqualValues(t, 1800, quote.PrepaidTaxCents)
	p.AmountCents = 0
	p.TopUpOrderIds = ids
	p.TaxQuote = "stale"
	_, _, _, _, err = CreateInvoiceTicket(p)
	require.ErrorIs(t, err, ErrInvoiceTaxQuoteChanged)
	p.TaxQuote = quote.Token
	second, rest, _, _, err := CreateInvoiceTicket(p)
	require.NoError(t, err)
	assert.Equal(t, 300., rest.TotalMoney)
	assert.Nil(t, rest.TaxCharge)
	orders, err = GetEligibleInvoiceOrders(user.Id, "ordinary")
	require.NoError(t, err)
	assert.Empty(t, orders)
	_, detail, err := GetTicketInvoiceDetail(second.Id)
	require.NoError(t, err)
	require.Len(t, detail, 1)
	assert.Equal(t, 300., detail[0].Money)
	assert.Equal(t, common.GetPointer(500.), detail[0].OriginalRechargeMoney)
	for _, id := range []int{first.Id, second.Id} {
		_, _, _, err = UpdateInvoiceStatus(id, user.Id, InvoiceStatusIssued)
		require.NoError(t, err)
	}
	_, _, _, _, err = CreateInvoiceTicket(p)
	require.Error(t, err)
}

func TestAmountInvoiceRefundShares(t *testing.T) {
	f := newRefundFinanceFixture(t)
	seedRefundFinanceOrder(t, f.user.Id, 47000, 50000, 3000, 1)
	require.NoError(t, DB.Model(&f.user).Updates(map[string]any{"quota": 23500, "used_quota": 23500}).Error)
	p := createInvoiceTicketParams(&f.user, nil)
	p.InvoiceType = "ordinary"
	for _, amount := range []int64{20000, 30000} {
		p.AmountCents = amount
		ticket, _, _, _, err := CreateInvoiceTicket(p)
		require.NoError(t, err)
		_, _, _, err = UpdateInvoiceStatus(ticket.Id, f.admin.Id, InvoiceStatusIssued)
		require.NoError(t, err)
	}
	detail, err := quoteRefundFinanceTx(DB, f.user.Id, 23500)
	require.NoError(t, err)
	require.NoError(t, createRefundInvoiceCorrectionsTx(DB, &TicketRefund{TicketId: 901, UserId: f.user.Id}, detail.Allocations))
	var corrections []RefundInvoiceCorrection
	require.NoError(t, DB.Where("refund_ticket_id = ?", 901).Order("id ASC").Find(&corrections).Error)
	require.Len(t, corrections, 2)
	assert.EqualValues(t, 20000, corrections[0].ReissueCents)
	assert.EqualValues(t, 5000, corrections[1].ReissueCents)
	require.NoError(t, DB.Where("refund_ticket_id = ?", 901).Delete(&RefundInvoiceCorrection{}).Error)
	params := financeRefundParams(f.user, 23500)
	params.OriginalWorkflow = true
	ticket, _, _, err := CreateRefundTicket(params)
	require.NoError(t, err)
	data, err := GetRefundInvoiceExport(ticket.Id)
	require.NoError(t, err)
	require.NotNil(t, data)
	require.Len(t, data.Invoices, 2)
	assert.EqualValues(t, 25000, data.CashCents)
	assert.EqualValues(t, 20000, data.Invoices[0].ReissueCents)
	assert.EqualValues(t, 5000, data.Invoices[1].ReissueCents)
}

func TestAmountInvoiceHistoricalRefundAndReapply(t *testing.T) {
	f := newRefundFinanceFixture(t)
	require.NoError(t, SaveInvoiceTaxConfig(InvoiceTaxConfig{ModuleEnabled: true, Enabled: true, Mode: "vat", OrdinaryRateBps: 600, LegacyFreeOrdinaryEnabled: true, LegacyInvoiceBefore: 4102416000}))
	old := seedInvoiceTicketTopUp(t, f.user.Id, "historical-free", 3000)
	recent := seedRefundFinanceOrder(t, f.user.Id, 47000, 50000, 3000, 2)
	require.NoError(t, DB.Model(&TopUp{}).Where("id = ?", old).Updates(map[string]any{"create_time": 1, "complete_time": 1}).Error)
	require.NoError(t, DB.Model(recent).Update("create_time", 2).Error)
	for _, row := range []RefundOrderAllocation{{UserID: f.user.Id, TopUpID: old, OriginalPaidCents: 300000, RefundCents: 82136, Status: "committed", RefundTicketID: 601}, {UserID: f.user.Id, TopUpID: recent.Id, OriginalPaidCents: 50000, RefundCents: 27515, RefundTaxCents: 1651, Status: "committed", RefundTicketID: 601}} {
		require.NoError(t, DB.Create(&row).Error)
	}
	cents, err := AvailableInvoiceCents(f.user.Id, "ordinary")
	require.NoError(t, err)
	require.EqualValues(t, 240349, cents)
	p := createInvoiceTicketParams(&f.user, nil)
	p.InvoiceType = "ordinary"
	p.AmountCents = 50000
	ticket, inv, _, parts, err := CreateInvoiceTicket(p)
	require.NoError(t, err)
	require.Len(t, parts, 2)
	assert.Equal(t, 224.85, parts[0].Money)
	assert.Equal(t, 275.15, parts[1].Money)
	assert.Equal(t, 500., inv.TotalMoney)
	cents, err = AvailableInvoiceCents(f.user.Id, "ordinary")
	require.NoError(t, err)
	assert.EqualValues(t, 190349, cents)
	orders, err := GetEligibleInvoiceOrders(f.user.Id, "ordinary")
	require.NoError(t, err)
	require.Len(t, orders, 1)
	assert.Equal(t, old, orders[0].Id)
	assert.Equal(t, 1903.49, orders[0].Money)
	p.AmountCents = 0
	p.TopUpOrderIds = []int{old}
	rest, _, _, _, err := CreateInvoiceTicket(p)
	require.NoError(t, err)
	_, rows, err := GetTicketInvoiceDetail(rest.Id)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, common.GetPointer(3000.), rows[0].OriginalRechargeMoney)
	assert.Equal(t, 1903.49, rows[0].Money)
	_, err = CloseUserTicket(ticket.Id, f.user.Id)
	require.NoError(t, err)
	cents, err = AvailableInvoiceCents(f.user.Id, "ordinary")
	require.NoError(t, err)
	assert.EqualValues(t, 50000, cents)
	_, err = CloseUserTicket(rest.Id, f.user.Id)
	require.NoError(t, err)
	cents, err = AvailableInvoiceCents(f.user.Id, "ordinary")
	require.NoError(t, err)
	assert.EqualValues(t, 240349, cents)
}

func TestAmountInvoiceLaterRechargeUnaffectedByHold(t *testing.T) {
	f := newRefundFinanceFixture(t)
	seedRefundFinanceOrder(t, f.user.Id, 300000, 300000, 0, 1)
	require.NoError(t, DB.Model(&f.user).Update("quota", 300000).Error)
	params := financeRefundParams(f.user, 300000)
	params.OriginalWorkflow = true
	ticket, _, _, err := CreateRefundTicket(params)
	require.NoError(t, err)
	seedRefundFinanceOrder(t, f.user.Id, 47000, 50000, 3000, 2)
	require.NoError(t, DB.Model(&f.user).Updates(map[string]any{"quota": 14000, "used_quota": 33000}).Error)
	cents, err := AvailableInvoiceCents(f.user.Id, "ordinary")
	require.NoError(t, err)
	assert.EqualValues(t, 50000, cents)
	cents, err = AvailableInvoiceCents(f.user.Id, "special")
	require.NoError(t, err)
	assert.Zero(t, cents)
	_, _, _, _, err = UpdateRefundStatus(UpdateRefundStatusParams{OriginalWorkflow: true, TicketId: ticket.Id, AdminId: f.admin.Id, RefundStatus: RefundStatusRefunded})
	require.NoError(t, err)
	cents, err = AvailableInvoiceCents(f.user.Id, "ordinary")
	require.NoError(t, err)
	assert.EqualValues(t, 50000, cents)
}
