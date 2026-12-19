package model

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

type InvoiceIssuerAmount struct {
	AccountName string `json:"account_name"`
	AmountCents int64  `json:"amount_cents"`
}

func invoiceOrderIssuerName(order TopUp) (string, error) {
	var snapshot struct {
		GatewayID   string `json:"gateway_id"`
		AccountName string `json:"account_name"`
	}
	if order.EpayCredentials != "" {
		if err := common.UnmarshalJsonStr(order.EpayCredentials, &snapshot); err != nil {
			return "", err
		}
	}
	name := strings.TrimSpace(snapshot.AccountName)
	if snapshot.GatewayID == "" || snapshot.GatewayID == "private" || name == "" {
		return "-", nil
	}
	return name, nil
}

func attachInvoiceIssuerAmounts(db *gorm.DB, items []*InvoiceExportItem, itemOrderIDs [][]int) error {
	ids := make([]int, 0)
	seen := map[int]bool{}
	for _, orderIDs := range itemOrderIDs {
		for _, id := range orderIDs {
			if !seen[id] {
				ids = append(ids, id)
				seen[id] = true
			}
		}
	}
	orders := map[int]TopUp{}
	for start := 0; start < len(ids); start += 500 {
		var batch []TopUp
		if err := db.Select("id", "user_id", "money", "status", "source", "payment_method", "checkout_version", "payment_total_cents", "epay_credentials").Where("id IN ?", ids[start:min(start+500, len(ids))]).Find(&batch).Error; err != nil {
			return err
		}
		for _, order := range batch {
			orders[order.Id] = order
		}
	}
	// Filter before counting orders and loading routing notes. Refund snapshots keep their IDs.
	for i, item := range items {
		if item.OrderAmounts != "" || item.AppliedAt <= 0 {
			continue
		}
		paid := make([]int, 0, len(itemOrderIDs[i]))
		for _, id := range itemOrderIDs[i] {
			if o := orders[id]; o.UserId == item.UserId && legacyInvoiceGift(o) {
				continue
			}
			paid = append(paid, id)
		}
		itemOrderIDs[i] = paid
	}
	var histories []*invoiceHistory
	byItem := make(map[int]*invoiceHistory)
	for i, item := range items {
		if item.OrderAmounts != "" || item.AppliedAt <= 0 {
			continue
		}
		total, err := invoiceMoneyCents(item.TotalMoney)
		if err != nil {
			return err
		}
		if h := legacyInvoiceHistory(item.UserId, item.AppliedAt, total-item.SeparateFeeCents, itemOrderIDs[i], orders); h != nil {
			byItem[i] = h
			histories = append(histories, h)
		}
	}
	if err := restoreInvoiceHistory(db, histories); err != nil {
		return err
	}
	for index, item := range items {
		total, err := invoiceMoneyCents(item.TotalMoney)
		if err != nil {
			return err
		}
		shares, err := invoiceShares(item.OrderAmounts, itemOrderIDs[index], item.TotalMoney)
		if err != nil {
			return err
		}
		if h := byItem[index]; h != nil {
			if h.amounts == nil {
				item.IssuerAmounts = []InvoiceIssuerAmount{{AccountName: "-", AmountCents: total}}
				continue
			}
			shares = h.amounts
		}
		rows := make([]InvoiceIssuerAmount, 0)
		positions := map[string]int{}
		seenOrders := map[int]bool{}
		var attributed, orderTotal int64
		ambiguous := false
		for _, id := range itemOrderIDs[index] {
			if seenOrders[id] {
				continue
			}
			seenOrders[id] = true
			order, ok := orders[id]
			if !ok || order.UserId != item.UserId || order.Status != common.TopUpStatusSuccess {
				continue
			}
			if item.OrderAmounts == "" && legacyInvoiceGift(order) {
				continue
			}
			amount, err := invoiceMoneyCents(order.Money)
			if order.CheckoutVersion == 1 {
				amount = order.PaymentTotalCents
			}
			if shares != nil {
				amount = shares[id]
			}
			if err != nil || amount <= 0 || amount > total-orderTotal {
				ambiguous = true
				break
			}
			orderTotal += amount
			name, err := invoiceOrderIssuerName(order)
			if err != nil {
				return err
			}
			if name == "-" {
				continue
			}
			position, exists := positions[name]
			if !exists {
				position = len(rows)
				positions[name] = position
				rows = append(rows, InvoiceIssuerAmount{AccountName: name})
			}
			rows[position].AmountCents += amount
			attributed += amount
		}
		// Historical invoices have no per-order allocation snapshot. Never guess
		// how refunds or deductions reduced amounts across different issuers.
		if ambiguous {
			rows = nil
			attributed = 0
		}
		if attributed < total || len(rows) == 0 {
			rows = append(rows, InvoiceIssuerAmount{AccountName: "-", AmountCents: total - attributed})
		}
		item.IssuerAmounts = rows
	}
	return nil
}
