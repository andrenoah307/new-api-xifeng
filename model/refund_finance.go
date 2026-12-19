package model

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math"

	"github.com/QuantumNous/new-api/common"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

var ErrRefundFinanceReview = errors.New("refund requires financial reconciliation")
var ErrRefundFinancePending = errors.New("complete the pending refund or invoice application first")
var ErrRefundFinanceCorrectionPending = errors.New("complete invoice reversal and reissue before confirming the refund")
var ErrRefundSettlementUnconfirmed = errors.New("refund is waiting for settlement verification; funds cannot be released")

const RefundSettlementWaiting = "waiting"

type RefundOrderAllocation struct {
	LegacyCutoff            int64  `json:"legacy_cutoff,omitempty" gorm:"type:bigint"`
	LegacyBasis             string `json:"legacy_basis,omitempty" gorm:"size:32"`
	GiftRecoveryReason      string `json:"gift_recovery_reason" gorm:"size:32"`
	RemainingPaidValueCents int64  `json:"remaining_paid_value_cents" gorm:"type:bigint"`
	RemainingGiftValueCents int64  `json:"remaining_gift_value_cents" gorm:"type:bigint"`
	RefundGiftValueCents    int64  `json:"refund_gift_value_cents" gorm:"type:bigint"`
	GiftPolicyVersion       int    `json:"gift_policy_version"`
	OriginalGiftQuota       int64  `json:"original_gift_quota" gorm:"type:bigint"`
	RefundGiftQuota         int64  `json:"refund_gift_quota" gorm:"type:bigint"`
	ID                      int    `json:"id"`
	RefundTicketID          int    `json:"refund_ticket_id" gorm:"uniqueIndex:idx_refund_order;index"`
	TopUpID                 int    `json:"top_up_id" gorm:"uniqueIndex:idx_refund_order;index"`
	UserID                  int    `json:"user_id" gorm:"index"`
	TradeNo                 string `json:"trade_no" gorm:"size:255"`
	InvoiceTicketID         int    `json:"invoice_ticket_id"`
	OriginalQuota           int64  `json:"original_quota" gorm:"type:bigint"`
	QuotaPerUnit            string `json:"quota_per_unit" gorm:"size:32"`
	UsedQuota               int64  `json:"used_quota" gorm:"type:bigint"`
	RefundableQuota         int64  `json:"refundable_quota" gorm:"type:bigint"`
	RefundQuota             int64  `json:"refund_quota" gorm:"type:bigint"`
	OriginalPaidCents       int64  `json:"original_paid_cents" gorm:"type:bigint"`
	OriginalTaxCents        int64  `json:"original_tax_cents" gorm:"type:bigint"`
	RefundCents             int64  `json:"refund_cents" gorm:"type:bigint"`
	RefundTaxCents          int64  `json:"refund_tax_cents" gorm:"type:bigint"`
	RemainingInvoiceCents   int64  `json:"remaining_invoice_cents" gorm:"type:bigint"`
	UsedInvoiceCents        int64  `json:"used_invoice_cents" gorm:"type:bigint"`
	Status                  string `json:"status" gorm:"size:16;index"`
}

type RefundFinanceDetail struct {
	RefundGiftValueCents int64                     `json:"refund_gift_value_cents"`
	CalculationVersion   int                       `json:"calculation_version,omitempty"`
	RefundGiftQuota      int64                     `json:"refund_gift_quota"`
	RefundOrderType      string                    `json:"refund_order_type,omitempty"`
	WorkflowState        string                    `json:"workflow_state,omitempty"`
	Blockers             []FinanceBlocker          `json:"blockers"`
	SourceRevision       string                    `json:"source_revision,omitempty"`
	SettlementStatus     string                    `json:"settlement_status,omitempty"`
	WaitingReason        string                    `json:"waiting_reason,omitempty"`
	QuoteToken           string                    `json:"quote_token,omitempty"`
	Version              int                       `json:"version"`
	RefundCashCents      int64                     `json:"refund_cash_cents"`
	RefundTaxCents       int64                     `json:"refund_tax_cents"`
	Allocations          []RefundOrderAllocation   `json:"allocations"`
	InvoiceCorrections   []RefundInvoiceCorrection `json:"invoice_corrections"`
}

// Cumulative rounding makes repeated partial refunds conserve the original cents.
func refundProportionalCents(cents, quota, totalQuota int64) int64 {
	return decimal.NewFromInt(cents).Mul(decimal.NewFromInt(quota)).DivRound(decimal.NewFromInt(totalQuota), 0).IntPart()
}

func quoteRefundFinanceTx(tx *gorm.DB, userID, quota int, excludedTicket ...int) (*RefundFinanceDetail, error) {
	if quota <= 0 {
		return nil, ErrTicketRefundQuotaInvalid
	}
	var pending int64
	query := tx.Model(&TicketRefund{}).Where("user_id = ? AND refund_status = ?", userID, RefundStatusPending)
	if len(excludedTicket) > 0 {
		query = query.Where("ticket_id != ?", excludedTicket[0])
	}
	if err := query.Count(&pending).Error; err != nil {
		return nil, err
	}
	if pending != 0 {
		return nil, ErrRefundFinancePending
	}
	var legacy int64
	if err := tx.Model(&TicketRefund{}).Where("user_id = ? AND refund_status = ? AND finance_version = 0", userID, RefundStatusRefunded).Count(&legacy).Error; err != nil {
		return nil, err
	}
	if legacy != 0 {
		return nil, ErrRefundFinanceReview
	}
	cap, err := getUserMaxRefundableQuotaTx(tx, userID, excludedTicket...)
	if err != nil {
		return nil, err
	}
	if quota > cap {
		return nil, ErrTicketRefundQuotaExceed
	}
	orders, bonus, err := loadRefundPaymentSources(tx, userID)
	if err != nil {
		return nil, err
	}
	if len(orders) == 0 || len(orders) > 10000 {
		return nil, ErrRefundFinanceReview
	}
	var previous []RefundOrderAllocation
	if err := tx.Where("user_id = ? AND status = ?", userID, "committed").Limit(100001).Find(&previous).Error; err != nil {
		return nil, err
	}
	if len(previous) > 100000 {
		return nil, ErrRefundFinanceReview
	}
	prior := map[int]RefundOrderAllocation{}
	var recoveredGift int64
	for _, row := range previous {
		if row.RefundGiftQuota < 0 || row.RefundGiftQuota > math.MaxInt64-recoveredGift {
			return nil, ErrRefundFinanceReview
		}
		recoveredGift += row.RefundGiftQuota
		old := prior[row.TopUpID]
		if row.RefundQuota < 0 || (row.RefundQuota == 0 && (row.RefundGiftQuota == 0 || row.RefundCents != 0 || row.RefundTaxCents != 0)) || row.RefundCents < 0 || row.RefundTaxCents < 0 || old.RefundQuota > math.MaxInt64-row.RefundQuota || old.RefundCents > math.MaxInt64-row.RefundCents || old.RefundTaxCents > math.MaxInt64-row.RefundTaxCents {
			return nil, ErrRefundFinanceReview
		}
		old.RefundQuota += row.RefundQuota
		old.RefundCents += row.RefundCents
		old.RefundTaxCents += row.RefundTaxCents
		prior[row.TopUpID] = old
	}
	var totalRemaining int64
	for _, order := range orders {
		// Old floating-point prices and unallocated historic tax payments need review.
		if order.CheckoutVersion != 1 || !IsCNYInvoiceTopUp(&order) || order.QuotaGranted <= 0 || order.PaymentTotalCents <= 0 || order.PaymentTotalCents > 1000000000000000 || order.InvoiceNetCents < 0 || order.InvoiceTaxCents < 0 || order.InvoiceTaxCents > order.PaymentTotalCents || order.InvoiceNetCents != order.PaymentTotalCents-order.InvoiceTaxCents {
			return nil, ErrRefundFinanceReview
		}
		old := prior[order.Id]
		if old.RefundQuota > order.QuotaGranted || old.RefundCents > order.PaymentTotalCents || old.RefundTaxCents > order.InvoiceTaxCents {
			return nil, ErrRefundFinanceReview
		}
		remaining := order.QuotaGranted - old.RefundQuota
		if totalRemaining > math.MaxInt64-remaining {
			return nil, ErrRefundFinanceReview
		}
		totalRemaining += remaining
	}
	if int64(cap) > totalRemaining {
		return nil, ErrRefundFinanceReview
	}
	// A wallet balance alone cannot distinguish unused cash from manual credits.
	// Require the durable aggregate ledger to reconcile before attributing usage.
	var owner User
	if err := tx.Select("quota, used_quota, aff_history, aff_quota").First(&owner, userID).Error; err != nil {
		return nil, err
	}
	held, err := refundProvisionalHoldTx(tx, userID, excludedTicket...)
	if err != nil {
		return nil, err
	}
	if int64(owner.Quota) > math.MaxInt64-int64(held) {
		return nil, ErrRefundFinanceReview
	}
	owner.Quota += held
	if owner.Quota < 0 || owner.UsedQuota < 0 || owner.AffHistoryQuota < 0 || owner.AffQuota < 0 {
		return nil, ErrRefundFinanceReview
	}
	var balanceTax int64
	if err := tx.Model(&InvoiceTaxCharge{}).Where("user_id = ? AND status = ? AND payment_method = ?", userID, "paid", "balance").Select("COALESCE(SUM(quota),0)").Scan(&balanceTax).Error; err != nil {
		return nil, err
	}
	if bonus < 0 || balanceTax < 0 {
		return nil, ErrRefundFinanceReview
	}
	if recoveredGift > bonus {
		return nil, ErrRefundFinanceReview
	}
	bonus -= recoveredGift
	known := decimal.NewFromInt(totalRemaining).Add(decimal.NewFromInt(bonus)).Add(decimal.NewFromInt(max(int64(0), int64(owner.AffHistoryQuota)-int64(owner.AffQuota))))
	accounted := decimal.NewFromInt(int64(owner.Quota)).Add(decimal.NewFromInt(int64(owner.UsedQuota))).Add(decimal.NewFromInt(balanceTax))
	if !known.Equal(accounted) {
		return nil, ErrRefundFinanceReview
	}
	var invoices []TicketInvoice
	if err := activeInvoiceOrders(tx).Where("ticket_invoices.user_id = ? AND ticket_invoices.invoice_status IN ?", userID, []int{InvoiceStatusPending, InvoiceStatusIssued}).Find(&invoices).Error; err != nil {
		return nil, err
	}
	invoiceByOrder := map[int]TicketInvoice{}
	for _, invoice := range invoices {
		ids, err := invoice.GetTopUpOrderIDs()
		if err != nil {
			return nil, ErrRefundFinanceReview
		}
		for _, id := range ids {
			if prior, exists := invoiceByOrder[id]; exists {
				if prior.OrderAmounts == "" || invoice.OrderAmounts == "" {
					return nil, ErrRefundFinanceReview
				}
				if prior.InvoiceStatus == InvoiceStatusPending {
					continue
				}
			}
			invoiceByOrder[id] = invoice
		}
	}
	result := &RefundFinanceDetail{Version: 1, CalculationVersion: 2, Allocations: []RefundOrderAllocation{}, InvoiceCorrections: []RefundInvoiceCorrection{}}
	lots, err := refundCreditLotsTx(tx, userID, orders)
	if err != nil {
		return nil, err
	}
	if len(excludedTicket) > 0 {
		var refund TicketRefund
		if err := tx.Where("ticket_id = ? AND user_id = ?", excludedTicket[0], userID).First(&refund).Error; err != nil {
			return nil, err
		}
		if refund.OrderReservationVersion == 1 {
			rows, err := refundReservedOrdersTx(tx, &refund)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				lot := lots[row.TopUpID]
				lot.PaidRemaining += row.RefundQuota
				lot.GiftRemaining += row.RefundGiftQuota
				lot.RefundedPaid -= row.RefundQuota
				lot.RefundedCash -= row.RefundCents
				lot.RecoveredGift -= row.RefundGiftQuota
				if row.GiftPolicyVersion != 0 {
					lot.GiftPolicyCash -= row.RefundCents
				}
				lots[row.TopUpID] = lot
			}
		}
	}
	config, err := GetInvoiceTaxConfig(tx)
	if err != nil {
		return nil, err
	}
	requested := int64(quota)
	for _, order := range orders {
		old := prior[order.Id]
		lot := lots[order.Id]
		consumed, available := lot.UsedPaid, lot.PaidRemaining
		take := min(requested, available)
		if take == 0 {
			continue
		}
		if config.SeparateRefundInvoiceTypes {
			orderType := "without_invoice"
			switch order.InvoiceType {
			case "ordinary", "special":
				orderType = "with_invoice"
			case "", "none":
			default:
				return nil, ErrRefundFinanceReview
			}
			if result.RefundOrderType != "" && result.RefundOrderType != orderType {
				// Stop at the FIFO boundary; never redistribute consumption by category.
				requested = 0
				break
			}
			result.RefundOrderType = orderType
		}
		invoice := invoiceByOrder[order.Id]
		if invoice.InvoiceStatus == InvoiceStatusPending {
			return nil, ErrRefundFinancePending
		}
		if invoice.OrderAmounts != "" {
			invoice.TicketId = 0
		} // Per-ticket corrections are derived from the split snapshots.
		if invoice.TicketId != 0 {
			var chargeCount int64
			if err := tx.Model(&InvoiceTaxCharge{}).Where("ticket_id = ? AND status = ? AND fee_cents > 0", invoice.TicketId, "paid").Count(&chargeCount).Error; err != nil {
				return nil, err
			}
			if chargeCount != 0 {
				return nil, ErrRefundFinanceReview
			}
		}
		cash := refundProportionalCents(order.PaymentTotalCents, old.RefundQuota+take, order.QuotaGranted) - old.RefundCents
		tax := refundProportionalCents(order.InvoiceTaxCents, old.RefundCents+cash, order.PaymentTotalCents) - old.RefundTaxCents
		if cash < 0 || tax < 0 || tax > cash || result.RefundCashCents > math.MaxInt64-cash || result.RefundTaxCents > math.MaxInt64-tax {
			return nil, ErrRefundFinanceReview
		}
		row := RefundOrderAllocation{TopUpID: order.Id, UserID: userID, TradeNo: order.TradeNo, InvoiceTicketID: invoice.TicketId, OriginalQuota: order.QuotaGranted, UsedQuota: consumed, RefundableQuota: available, RefundQuota: take, OriginalPaidCents: order.PaymentTotalCents, OriginalTaxCents: order.InvoiceTaxCents, RefundCents: cash, RefundTaxCents: tax, RemainingInvoiceCents: order.PaymentTotalCents - old.RefundCents - cash, UsedInvoiceCents: refundProportionalCents(order.PaymentTotalCents, consumed, order.QuotaGranted), Status: "reserved"}
		row.QuotaPerUnit = decimal.NewFromFloat(common.QuotaPerUnit).String()
		row.RemainingPaidValueCents = refundProportionalCents(order.PaymentTotalCents, old.RefundQuota+available, order.QuotaGranted) - old.RefundCents - cash
		result.Allocations = append(result.Allocations, row)
		result.RefundCashCents += cash
		result.RefundTaxCents += tax
		requested -= take
		if requested == 0 {
			break
		}
	}
	if requested != 0 {
		return nil, ErrTicketRefundQuotaExceed
	}
	if err := applyRefundGiftRecovery(orders, lots, result, RefundGiftPriorExpiry); err != nil {
		return nil, err
	}
	if result.RefundCashCents > 9007199254740991 {
		return nil, ErrRefundFinanceReview
	}
	if len(excludedTicket) > 0 {
		var refund TicketRefund
		if err := tx.Where("ticket_id = ? AND user_id = ?", excludedTicket[0], userID).First(&refund).Error; err != nil {
			return nil, err
		}
		report, err := refundReconciliationReportTx(tx, refund)
		if err != nil {
			return nil, err
		}
		result.SourceRevision = report.Revision
	}
	encoded, err := common.Marshal(result)
	if err != nil {
		return nil, err
	}
	result.QuoteToken = fmt.Sprintf("%x", sha256.Sum256(encoded))
	return result, nil
}

func QuoteRefundFinance(userID, quota int, ticketIDs ...int) (*RefundFinanceDetail, error) {
	if quota <= 0 {
		return nil, ErrTicketRefundQuotaInvalid
	}
	detail := &RefundFinanceDetail{Version: 1, SettlementStatus: RefundSettlementWaiting, WaitingReason: "settlement_unconfirmed", Allocations: []RefundOrderAllocation{}, InvoiceCorrections: []RefundInvoiceCorrection{}}
	err := DB.Transaction(func(tx *gorm.DB) error {
		var owner User
		if err := lockForUpdate(tx).First(&owner, userID).Error; err != nil {
			return err
		}
		var refund TicketRefund
		err := tx.Where("user_id = ? AND refund_status = ?", userID, RefundStatusPending).First(&refund).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if len(ticketIDs) > 0 {
				return ErrTicketRefundNotPending
			}
			return nil
		}
		if err != nil {
			return err
		}
		if len(ticketIDs) > 0 {
			if refund.TicketId != ticketIDs[0] {
				return ErrTicketRefundNotPending
			}
			quota = refund.RefundQuota
		}
		if refund.SettlementVerified {
			return ErrTicketRefundNotPending
		}
		if err := verifyRefundLiabilitiesTx(tx, userID); err != nil {
			if errors.Is(err, ErrRefundSettlementUnconfirmed) {
				return nil
			}
			return err
		}
		cap, err := getUserMaxRefundableQuotaTx(tx, userID, refund.TicketId)
		if err != nil {
			return err
		}
		detail, err = quoteRefundFinanceTx(tx, userID, min(quota, cap), refund.TicketId)
		if errors.Is(err, ErrRefundFinanceReview) || errors.Is(err, ErrRefundFinancePending) {
			report, reportErr := refundReconciliationReportTx(tx, refund)
			if reportErr != nil {
				return reportErr
			}
			detail = &RefundFinanceDetail{Version: 1, SettlementStatus: RefundSettlementWaiting, WaitingReason: "financial_reconciliation", WorkflowState: "needs_reconciliation", Blockers: report.Blockers, Allocations: []RefundOrderAllocation{}, InvoiceCorrections: []RefundInvoiceCorrection{}}
			if report.Stage == "awaiting_review" {
				detail.WorkflowState, detail.WaitingReason = report.Stage, report.Stage
			}
			return nil
		}
		return err
	})
	return detail, err
}

// Confirmation is owner-only and repeats the quote under the admission lock.
func ConfirmRefundFinance(userID, ticketID, quota int, token string) (*TicketRefund, error) {
	var refund TicketRefund
	err := DB.Transaction(func(tx *gorm.DB) error {
		var owner User
		if err := lockForUpdate(tx).First(&owner, userID).Error; err != nil {
			return err
		}
		if err := lockForUpdate(tx).Where("ticket_id = ? AND user_id = ? AND refund_status = ?", ticketID, userID, RefundStatusPending).First(&refund).Error; err != nil {
			return err
		}
		if refund.SettlementVerified {
			if quota != refund.RefundQuota || token != refund.SettlementQuote {
				return ErrInvoiceTaxQuoteChanged
			}
			return AttachRefundFinance(tx, &refund)
		}
		if !refund.hasProvisionalRefundHold() {
			return ErrRefundFinanceReview
		}
		if err := verifyRefundLiabilitiesTx(tx, userID); err != nil {
			return err
		}
		detail, err := quoteRefundFinanceTx(tx, userID, quota, ticketID)
		if err != nil {
			return err
		}
		var allocated int64
		for _, row := range detail.Allocations {
			allocated += row.RefundQuota
		}
		if token == "" || token != detail.QuoteToken || allocated != int64(quota) {
			return ErrInvoiceTaxQuoteChanged
		}
		previousHold := refund.FrozenQuota
		if int64(owner.Quota) > math.MaxInt64-int64(previousHold) {
			return ErrRefundFinanceReview
		}
		available := int64(owner.Quota) + int64(previousHold)
		if int64(quota) > available || detail.RefundGiftQuota > available-int64(quota) {
			return ErrTicketRefundQuotaExceed
		}
		refund.RefundQuota, refund.FrozenQuota = quota, quota
		refund.RefundGiftQuota = detail.RefundGiftQuota
		refund.FrozenQuota += int(detail.RefundGiftQuota)
		refund.FinanceVersion, refund.RefundCashCents = 1, detail.RefundCashCents
		for i := range detail.Allocations {
			detail.Allocations[i].RefundTicketID = ticketID
		}
		if refund.OrderReservationVersion == 1 {
			if err := tx.Where("refund_ticket_id = ? AND status = ?", ticketID, "held").Delete(&RefundOrderAllocation{}).Error; err != nil {
				return err
			}
		}
		if err := tx.Create(&detail.Allocations).Error; err != nil {
			return err
		}
		if err := createRefundInvoiceCorrectionsTx(tx, &refund, detail.Allocations); err != nil {
			return err
		}
		if err := applyRefundWalletDeltaTx(tx, userID, previousHold-refund.FrozenQuota); err != nil {
			return err
		}
		refund.SettlementVerified = true
		refund.OrderReservationVersion = 1
		refund.SettlementQuote = token
		if err := tx.Model(&refund).Updates(map[string]any{"refund_quota": quota, "refund_gift_quota": refund.RefundGiftQuota, "frozen_quota": refund.FrozenQuota, "finance_version": 1, "refund_cash_cents": detail.RefundCashCents, "settlement_verified": true, "settlement_quote": token, "order_reservation_version": 1}).Error; err != nil {
			return err
		}
		if err := tx.Create(&TicketMessage{TicketId: ticketID, UserId: userID, Username: owner.Username, Role: owner.Role, Content: fmt.Sprintf("Refund amount confirmed: %d cents; frozen quota: %d", detail.RefundCashCents, refund.FrozenQuota), CreatedTime: common.GetTimestamp()}).Error; err != nil {
			return err
		}
		return AttachRefundFinance(tx, &refund)
	})
	if err != nil {
		return nil, err
	}
	_ = InvalidateUserCache(userID)
	return &refund, nil
}

// Only the current unverified ticket may include its own hold in a quote.
// No wallet credit is issued while reading or recalculating the quote.
func refundProvisionalHoldTx(tx *gorm.DB, userID int, ticketIDs ...int) (int, error) {
	if len(ticketIDs) == 0 {
		return 0, nil
	}
	var refund TicketRefund
	if err := tx.Where("ticket_id = ? AND user_id = ? AND refund_status = ?", ticketIDs[0], userID, RefundStatusPending).First(&refund).Error; err != nil {
		return 0, err
	}
	if !refund.hasProvisionalRefundHold() {
		return 0, ErrRefundFinanceReview
	}
	return refund.FrozenQuota, nil
}

func prepareRefundFinanceTx(tx *gorm.DB, refund *TicketRefund, params CreateRefundTicketParams) error {
	required, err := refundFinanceRequired(tx, refund.UserId)
	if err != nil {
		return err
	}
	if !required {
		return nil
	}
	if _, err := uuid.Parse(params.RequestKey); err != nil {
		return ErrTicketRefundQuotaInvalid
	}
	detail, err := quoteRefundFinanceTx(tx, refund.UserId, refund.RefundQuota)
	if err != nil {
		return err
	}
	var allocated int64
	for _, row := range detail.Allocations {
		allocated += row.RefundQuota
	}
	if params.FinanceQuote != detail.QuoteToken || allocated != int64(refund.RefundQuota) {
		return ErrInvoiceTaxQuoteChanged
	}
	refund.FinanceVersion, refund.RefundCashCents = 1, detail.RefundCashCents
	refund.RefundGiftQuota = detail.RefundGiftQuota
	for i := range detail.Allocations {
		detail.Allocations[i].RefundTicketID = refund.TicketId
	}
	if err := tx.Create(&detail.Allocations).Error; err != nil {
		return err
	}
	if err := createRefundInvoiceCorrectionsTx(tx, refund, detail.Allocations); err != nil {
		return err
	}
	refund.Finance = detail
	return nil
}

func refundFinanceRequired(tx *gorm.DB, userID int) (bool, error) {
	config, err := GetInvoiceTaxConfig(tx)
	if err != nil {
		return false, err
	}
	if config.ModuleEnabled || config.SeparateRefundInvoiceTypes {
		return true, nil
	}
	var count int64
	err = tx.Model(&TopUp{}).Where("user_id = ? AND status = ? AND checkout_version = ?", userID, common.TopUpStatusSuccess, 1).Limit(1).Count(&count).Error
	return count > 0, err
}

func finalizeRefundFinanceTx(tx *gorm.DB, refund *TicketRefund, params UpdateRefundStatusParams) error {
	if refund.FinanceVersion != 1 {
		return nil
	}
	if params.QuotaMode != "" && params.QuotaMode != RefundQuotaModeWriteOff {
		return ErrTicketRefundQuotaModeInvalid
	}
	var actor User
	if err := tx.Where("id = ? AND status = ? AND role IN ?", params.AdminId, common.UserStatusEnabled, []int{common.RoleAdminUser, common.RoleRootUser}).First(&actor).Error; err != nil {
		return ErrTicketForbidden
	}
	var pending int64
	if err := tx.Model(&RefundInvoiceCorrection{}).Where("refund_ticket_id = ? AND status != ?", refund.TicketId, "completed").Count(&pending).Error; err != nil {
		return err
	}
	if pending != 0 {
		return ErrRefundFinanceCorrectionPending
	}
	if err := completeRefundPayoutTx(tx, refund, params); err != nil {
		return err
	}
	var rows []RefundOrderAllocation
	if err := tx.Where("refund_ticket_id = ?", refund.TicketId).Find(&rows).Error; err != nil {
		return err
	}
	var quota, cash, gift int64
	for _, row := range rows {
		if row.RefundGiftQuota < 0 || row.RefundGiftQuota > math.MaxInt64-gift {
			return ErrRefundFinanceReview
		}
		gift += row.RefundGiftQuota
		if row.Status != "reserved" || row.RefundQuota < 0 || (row.RefundQuota == 0 && (row.RefundGiftQuota == 0 || row.RefundCents != 0 || row.RefundTaxCents != 0)) || row.RefundCents < 0 || quota > math.MaxInt64-row.RefundQuota || cash > math.MaxInt64-row.RefundCents {
			return ErrRefundFinanceReview
		}
		quota += row.RefundQuota
		cash += row.RefundCents
	}
	if len(rows) == 0 || quota != int64(refund.RefundQuota) || cash != refund.RefundCashCents || gift != refund.RefundGiftQuota {
		return ErrRefundFinanceReview
	}
	result := tx.Model(&RefundOrderAllocation{}).Where("refund_ticket_id = ? AND status = ?", refund.TicketId, "reserved").Update("status", "committed")
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != int64(len(rows)) {
		return ErrRefundFinanceReview
	}
	return nil
}

func releaseRefundFinanceTx(tx *gorm.DB, refund *TicketRefund, cancelUnissued bool) error {
	var payouts int64
	if err := tx.Model(&RefundPayoutAttempt{}).Where("ticket_id = ? AND status != ?", refund.TicketId, "failed").Count(&payouts).Error; err != nil {
		return err
	}
	if payouts > 0 {
		return ErrRefundPayout
	}
	var corrections []RefundInvoiceCorrection
	if err := tx.Where("refund_ticket_id = ? AND status IN ?", refund.TicketId, []string{"pending", "processing", "completed"}).Find(&corrections).Error; err != nil {
		return err
	}
	for _, correction := range corrections {
		if correction.Status == "completed" || (correction.Status == "processing" && (!cancelUnissued || (correction.Version != 0 && correction.Phase != "red_processing"))) || correction.RedReference != "" || correction.ReissueReference != "" {
			return ErrRefundFinanceCorrectionPending
		}
		for _, document := range correction.Documents {
			if document.RedReference != "" || document.ReissueReference != "" {
				return ErrRefundFinanceCorrectionPending
			}
		}
	}
	if err := tx.Model(&RefundInvoiceCorrection{}).Where("refund_ticket_id = ? AND status IN ?", refund.TicketId, []string{"pending", "processing"}).Updates(map[string]interface{}{"status": "cancelled", "phase": "cancelled"}).Error; err != nil {
		return err
	}
	return tx.Model(&RefundOrderAllocation{}).Where("refund_ticket_id = ? AND status IN ?", refund.TicketId, []string{"reserved", "held"}).Update("status", "released").Error
}

func AttachRefundFinance(tx *gorm.DB, refund *TicketRefund) error {
	if refund.RefundStatus == RefundStatusPending && !refund.SettlementVerified {
		refund.SettlementStatus = RefundSettlementWaiting
	}
	if refund.FinanceVersion != 1 {
		return nil
	}
	detail := &RefundFinanceDetail{Version: 1, RefundCashCents: refund.RefundCashCents, Allocations: []RefundOrderAllocation{}, InvoiceCorrections: []RefundInvoiceCorrection{}}
	if refund.RefundStatus == RefundStatusPending && !refund.SettlementVerified {
		detail.SettlementStatus, detail.WaitingReason = RefundSettlementWaiting, "settlement_unconfirmed"
		report, err := refundReconciliationReportTx(tx, *refund)
		if err != nil {
			return err
		}
		detail.WorkflowState, detail.Blockers = report.Stage, report.Blockers
		if report.Stage == "needs_reconciliation" {
			detail.WaitingReason = "financial_reconciliation"
		}
		if report.Stage == "awaiting_review" || report.Stage == "awaiting_owner_confirmation" {
			detail.WaitingReason = report.Stage
		}
	}
	if err := tx.Where("refund_ticket_id = ?", refund.TicketId).Order("id ASC").Find(&detail.Allocations).Error; err != nil {
		return err
	}
	if err := tx.Where("refund_ticket_id = ?", refund.TicketId).Order("id ASC").Find(&detail.InvoiceCorrections).Error; err != nil {
		return err
	}
	for _, row := range detail.Allocations {
		detail.RefundTaxCents += row.RefundTaxCents
		detail.RefundGiftQuota += row.RefundGiftQuota
		detail.RefundGiftValueCents += row.RefundGiftValueCents
	}
	refund.Finance = detail
	return nil
}

// Invoice eligibility uses remaining paid amounts without rewriting payment snapshots.
func adjustInvoiceOrdersForRefunds(tx *gorm.DB, orders []*TopUp) ([]*TopUp, error) {
	if len(orders) == 0 {
		return orders, nil
	}
	locked, all, err := pendingRefundInvoiceOrders(tx, orders[0].UserId)
	if err != nil {
		return nil, err
	}
	if all {
		return []*TopUp{}, nil
	}
	ids := make([]int, 0, len(orders))
	for _, order := range orders {
		ids = append(ids, order.Id)
	}
	var allocations []RefundOrderAllocation
	if err := tx.Where("top_up_id IN ? AND status IN ?", ids, []string{"reserved", "committed", "held"}).Find(&allocations).Error; err != nil {
		return nil, err
	}
	paid, taxes := map[int]int64{}, map[int]int64{}
	originalTaxes := map[int]int64{}
	reserved := map[int]bool{}
	for _, row := range allocations {
		if row.UserID != orders[0].UserId {
			return nil, ErrRefundFinanceReview
		}
		if row.Status == "reserved" || row.Status == "held" {
			reserved[row.TopUpID] = true
			continue
		}
		if row.RefundCents < 0 || row.RefundTaxCents < 0 || paid[row.TopUpID] > math.MaxInt64-row.RefundCents || taxes[row.TopUpID] > math.MaxInt64-row.RefundTaxCents {
			return nil, ErrRefundFinanceReview
		}
		paid[row.TopUpID] += row.RefundCents
		taxes[row.TopUpID] += row.RefundTaxCents
		originalTaxes[row.TopUpID] = max(originalTaxes[row.TopUpID], row.OriginalTaxCents)
	}
	result := make([]*TopUp, 0, len(orders))
	for _, order := range orders {
		if reserved[order.Id] || locked[order.Id] {
			continue
		}
		if paid[order.Id] == 0 {
			result = append(result, order)
			continue
		}
		copyOrder := *order
		if copyOrder.CheckoutVersion == 0 && copyOrder.PaymentTotalCents == 0 {
			amount, err := invoiceMoneyCents(copyOrder.Money)
			if err != nil {
				return nil, err
			}
			copyOrder.PaymentTotalCents = amount
			copyOrder.InvoiceTaxCents = originalTaxes[order.Id]
		}
		if paid[order.Id] > copyOrder.PaymentTotalCents || taxes[order.Id] > copyOrder.InvoiceTaxCents || copyOrder.InvoiceTaxCents > copyOrder.PaymentTotalCents {
			return nil, ErrRefundFinanceReview
		}
		copyOrder.PaymentTotalCents -= paid[order.Id]
		copyOrder.InvoiceTaxCents -= taxes[order.Id]
		copyOrder.InvoiceNetCents = copyOrder.PaymentTotalCents - copyOrder.InvoiceTaxCents
		copyOrder.Money = decimal.NewFromInt(copyOrder.PaymentTotalCents).Div(decimal.NewFromInt(100)).InexactFloat64()
		if copyOrder.PaymentTotalCents > 0 {
			result = append(result, &copyOrder)
		}
	}
	return result, nil
}
