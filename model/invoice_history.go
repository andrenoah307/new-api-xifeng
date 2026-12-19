package model

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// Historical amounts are presentation data only. Never turn reconstructed
// shares into reservations or rewrite a saved invoice/refund snapshot.
type invoiceHistory struct {
	userID    int
	appliedAt int64
	total     int64
	amounts   map[int]int64
}

// Only mismatched whole-order invoices need refund history. Fetch the entire
// export page in bounded batches, then apply each invoice's own cutoff.
func restoreInvoiceHistory(db *gorm.DB, histories []*invoiceHistory) error {
	byOrder := make(map[int][]*invoiceHistory)
	var ids []int
	for _, h := range histories {
		for id := range h.amounts {
			if len(byOrder[id]) == 0 {
				ids = append(ids, id)
			}
			byOrder[id] = append(byOrder[id], h)
		}
	}
	for start := 0; start < len(ids); start += 500 {
		var rows []struct {
			TopUpID       int
			UserID        int
			RefundCents   int64
			ProcessedTime int64
		}
		err := db.Table("refund_order_allocations a").Select("a.top_up_id, a.user_id, a.refund_cents, r.processed_time").
			Joins("JOIN ticket_refunds r ON r.ticket_id = a.refund_ticket_id AND r.user_id = a.user_id").
			Where("a.top_up_id IN ? AND a.status = ? AND r.refund_status = ? AND r.processed_time > 0", ids[start:min(start+500, len(ids))], "committed", RefundStatusRefunded).Scan(&rows).Error
		if err != nil {
			return err
		}
		for _, row := range rows {
			for _, h := range byOrder[row.TopUpID] {
				if h.amounts == nil || row.UserID != h.userID || row.ProcessedTime > h.appliedAt {
					continue
				}
				if row.RefundCents < 0 || row.RefundCents >= h.amounts[row.TopUpID] {
					h.amounts = nil
					continue
				}
				h.amounts[row.TopUpID] -= row.RefundCents
			}
		}
	}
	for _, h := range histories {
		remaining := h.total
		for _, amount := range h.amounts {
			if amount <= 0 || amount > remaining {
				h.amounts = nil
				break
			}
			remaining -= amount
		}
		if remaining != 0 {
			h.amounts = nil
		}
	}
	return nil
}

// A gift is a historical display row, never a paid share or a refund basis.
func legacyInvoiceGift(o TopUp) bool {
	return o.Status == common.TopUpStatusSuccess && o.Source == "discount_bonus" && o.PaymentMethod == "discount_bonus" && o.CheckoutVersion == 0 && o.Money == 0 && o.PaymentTotalCents == 0
}

func legacyGiftOnlyInvoice(userID int, ids []int, orders map[int]TopUp) bool {
	for _, id := range ids {
		o := orders[id]
		if o.UserId != userID || !legacyInvoiceGift(o) {
			return false
		}
	}
	return len(ids) > 0
}

func legacyInvoiceHistory(userID int, appliedAt, total int64, ids []int, orders map[int]TopUp) *invoiceHistory {
	h := &invoiceHistory{userID: userID, appliedAt: appliedAt, total: total, amounts: make(map[int]int64, len(ids))}
	var gross int64
	for _, id := range ids {
		if _, ok := h.amounts[id]; ok {
			continue
		}
		o, ok := orders[id]
		if o.UserId == userID && legacyInvoiceGift(o) {
			continue
		}
		amount, err := invoiceMoneyCents(o.Money)
		if o.CheckoutVersion == 1 {
			amount = o.PaymentTotalCents
		}
		if !ok || o.UserId != userID || o.Status != common.TopUpStatusSuccess || err != nil || amount <= 0 || amount > 100000000000 {
			h.amounts = nil
			return h
		}
		h.amounts[id] = amount
		gross += amount
	}
	if gross == total {
		return nil
	}
	if gross < total || appliedAt <= 0 {
		h.amounts = nil
	}
	return h
}

// InvoiceBonus is staff-only context, never an invoice share.
type InvoiceBonus struct {
	Quota         int64  `json:"quota"`
	ParentTradeNo string `json:"parent_trade_no,omitempty"`
}

func GetStaffInvoiceDetail(ticketID int) (*TicketInvoice, []*TopUp, error) {
	inv, orders, err := GetTicketInvoiceDetail(ticketID)
	if err != nil || inv.OrderAmounts != "" {
		return inv, orders, err
	}
	gifts := map[string]*TopUp{}
	var numbers []string
	for _, o := range orders {
		if !legacyInvoiceGift(*o) {
			continue
		}
		o.InvoiceBonus = &InvoiceBonus{Quota: o.QuotaGranted}
		if no, ok := strings.CutSuffix(o.TradeNo, "_bonus"); ok && no != "" {
			gifts[no] = o
			numbers = append(numbers, no)
		}
	}
	if len(numbers) == 0 {
		return inv, orders, nil
	}
	var parents []TopUp
	if err := DB.Select("trade_no", "discount_code_id").Where("user_id = ? AND status = ? AND money > 0 AND trade_no IN ?", inv.UserId, common.TopUpStatusSuccess, numbers).Find(&parents).Error; err != nil {
		return nil, nil, err
	}
	for _, parent := range parents {
		if gift := gifts[parent.TradeNo]; gift != nil && gift.DiscountCodeId == parent.DiscountCodeId {
			gift.InvoiceBonus.ParentTradeNo = parent.TradeNo
		}
	}
	return inv, orders, nil
}
