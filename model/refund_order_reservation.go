package model

import (
	"errors"
	"math"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

// The wallet hold and its FIFO payment shares are created in the same transaction.
// Held shares are not a payout: they only exclude those credits from consumption.
func reserveRefundOrdersTx(tx *gorm.DB, refund *TicketRefund) error {
	var rows []RefundOrderAllocation
	var gifts int64
	if refund.FinanceVersion == 2 {
		// Application-balance calculation preserves noncash credits. Both methods
		// return the requested paid quota, so the configured gift recovery is the
		// larger verified wallet obligation until a method is explicitly chosen.
		plan, err := buildRefundInvoiceExportTx(tx, refund, 0, true, nil)
		if err != nil {
			return deferRefundOrderReservationTx(tx, refund, err)
		}
		return holdRefundExportTx(tx, refund, plan)
	} else {
		plan, err := quoteRefundFinanceTx(tx, refund.UserId, refund.RefundQuota, refund.TicketId)
		if err != nil {
			return deferRefundOrderReservationTx(tx, refund, err)
		}
		rows, gifts = plan.Allocations, plan.RefundGiftQuota
	}
	return applyRefundOrderHoldTx(tx, refund, rows, gifts)
}

func holdRefundExportTx(tx *gorm.DB, refund *TicketRefund, plan *RefundExportData) error {
	var rows []RefundOrderAllocation
	for _, p := range plan.Payments {
		rows = append(rows, RefundOrderAllocation{RefundTicketID: refund.TicketId, UserID: refund.UserId, TopUpID: p.OrderID, TradeNo: p.TradeNo, OriginalQuota: p.OriginalQuota, RefundQuota: p.RefundQuota, OriginalPaidCents: p.PaidCents, RefundCents: p.RefundCents, OriginalTaxCents: p.OriginalTaxCents, RefundTaxCents: p.RefundTaxCents, GiftPolicyVersion: p.GiftPolicyVersion, OriginalGiftQuota: p.OriginalGiftQuota, RefundGiftQuota: p.RefundGiftQuota, UsedQuota: p.UsedQuota, UsedInvoiceCents: p.UsedCents})
	}
	return applyRefundOrderHoldTx(tx, refund, rows, plan.RefundGiftQuota)
}

// Install one order plan, never a union of alternative allocations.
func applyRefundOrderHoldTx(tx *gorm.DB, refund *TicketRefund, rows []RefundOrderAllocation, gifts int64) error {
	var paid int64
	for i := range rows {
		row := &rows[i]
		if row.RefundQuota < 0 || row.RefundQuota > math.MaxInt64-paid {
			return ErrRefundFinanceReview
		}
		paid += row.RefundQuota
		row.RefundTicketID, row.Status = refund.TicketId, "held"
	}
	if paid != int64(refund.RefundQuota) || gifts < 0 || gifts > math.MaxInt64-paid || paid+gifts > int64(math.MaxInt) || len(rows) == 0 {
		return ErrRefundFinanceReview
	}
	if delta := refund.FrozenQuota - int(paid+gifts); delta != 0 {
		if err := applyRefundWalletDeltaTx(tx, refund.UserId, delta); err != nil {
			return err
		}
	}
	if err := tx.Create(&rows).Error; err != nil {
		return err
	}
	refund.RefundGiftQuota, refund.FrozenQuota, refund.OrderReservationVersion = gifts, int(paid+gifts), 1
	return tx.Model(refund).Updates(map[string]any{"refund_gift_quota": gifts, "frozen_quota": refund.FrozenQuota, "order_reservation_version": 1}).Error
}

// Unreconciled legacy payments may still enter the existing review workflow.
// Keep only the requested wallet hold until order shares can be established.
// Consumption follows the settlement guard; invoice allocation still needs evidence.
func deferRefundOrderReservationTx(tx *gorm.DB, refund *TicketRefund, err error) error {
	if !errors.Is(err, ErrRefundFinanceReview) && !errors.Is(err, ErrRefundExport) && !errors.Is(err, ErrFinanceEvidence) && !errors.Is(err, ErrRefundFinancePending) && !errors.Is(err, ErrTicketRefundQuotaExceed) {
		return err
	}
	refund.OrderReservationVersion = -1
	return tx.Model(refund).Update("order_reservation_version", -1).Error
}

func refundReservedOrdersTx(tx *gorm.DB, refund *TicketRefund) ([]RefundOrderAllocation, error) {
	var rows []RefundOrderAllocation
	if err := tx.Where("refund_ticket_id = ? AND user_id = ? AND status IN ?", refund.TicketId, refund.UserId, []string{"held", "reserved"}).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	paid, gift := decimal.Zero, decimal.Zero
	for _, row := range rows {
		if row.OriginalQuota <= 0 || row.RefundQuota < 0 || row.RefundQuota > row.OriginalQuota || row.RefundGiftQuota < 0 || row.RefundGiftQuota > row.OriginalGiftQuota || row.RefundCents < 0 || row.RefundCents > row.OriginalPaidCents || row.RefundTaxCents < 0 || row.RefundTaxCents > row.OriginalTaxCents || row.RefundTaxCents > row.RefundCents {
			return nil, ErrRefundFinanceReview
		}
		paid = paid.Add(decimal.NewFromInt(row.RefundQuota))
		gift = gift.Add(decimal.NewFromInt(row.RefundGiftQuota))
	}
	if len(rows) == 0 || !paid.Equal(decimal.NewFromInt(int64(refund.RefundQuota))) || !gift.Equal(decimal.NewFromInt(refund.RefundGiftQuota)) {
		return nil, ErrRefundFinanceReview
	}
	return rows, nil
}

// Approval may release part of a hold, but cannot silently acquire another order.
func reduceRefundOrderReservationTx(tx *gorm.DB, refund *TicketRefund, quota int) error {
	if quota <= 0 || quota > refund.RefundQuota || refund.RefundGiftQuota != 0 {
		return ErrTicketRefundQuotaInvalid
	}
	rows, err := refundReservedOrdersTx(tx, refund)
	if err != nil {
		return err
	}
	remaining := int64(quota)
	for _, row := range rows {
		take := min(remaining, row.RefundQuota)
		remaining -= take
		if take == row.RefundQuota {
			continue
		}
		var prior []RefundOrderAllocation
		if err := tx.Where("top_up_id = ? AND status = ?", row.TopUpID, "committed").Find(&prior).Error; err != nil {
			return err
		}
		var paid, cash, tax int64
		for _, old := range prior {
			if old.RefundQuota < 0 || old.RefundQuota > row.OriginalQuota-paid || old.RefundCents < 0 || old.RefundCents > row.OriginalPaidCents-cash || old.RefundTaxCents < 0 || old.RefundTaxCents > row.OriginalTaxCents-tax {
				return ErrRefundFinanceReview
			}
			paid, cash, tax = paid+old.RefundQuota, cash+old.RefundCents, tax+old.RefundTaxCents
		}
		if take > row.OriginalQuota-paid {
			return ErrRefundFinanceReview
		}
		updates := map[string]any{"refund_quota": take, "refund_cents": refundProportionalCents(row.OriginalPaidCents, paid+take, row.OriginalQuota) - cash, "refund_tax_cents": refundProportionalCents(row.OriginalTaxCents, paid+take, row.OriginalQuota) - tax}
		if take == 0 {
			updates["status"] = "released"
		}
		if err := tx.Model(&row).Updates(updates).Error; err != nil {
			return err
		}
	}
	return nil
}
