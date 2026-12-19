package model

import (
	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// Empty snapshots are historical whole-order claims. Never infer their shares
// from a ticket total: it can include a separately collected tax charge.
func invoiceShares(raw string, ids []int, total float64) (map[int]int64, error) {
	if raw == "" {
		return nil, nil
	}
	var shares map[int]int64
	remaining, err := invoiceMoneyCents(total)
	if err != nil || common.UnmarshalJsonStr(raw, &shares) != nil || len(shares) != len(ids) {
		return nil, ErrTicketInvoiceOrderInvalid
	}
	for _, id := range ids {
		if shares[id] <= 0 || shares[id] > remaining {
			return nil, ErrTicketInvoiceOrderInvalid
		}
		remaining -= shares[id]
	}
	if remaining != 0 {
		return nil, ErrTicketInvoiceOrderInvalid
	}
	return shares, nil
}

// A negative claim denotes a legacy whole-order invoice without per-order amounts.
func invoiceClaimedCents(tx *gorm.DB, userID int) (map[int]int64, error) {
	var claims []TicketInvoice
	if err := activeInvoiceOrders(tx).Select("top_up_order_ids, order_amounts, total_money").Where("user_id = ? AND invoice_status IN ?", userID, []int{InvoiceStatusPending, InvoiceStatusIssued}).Find(&claims).Error; err != nil {
		return nil, err
	}
	used := map[int]int64{}
	for _, claim := range claims {
		ids, err := claim.GetTopUpOrderIDs()
		if err != nil {
			return nil, err
		}
		shares, err := invoiceShares(claim.OrderAmounts, ids, claim.TotalMoney)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if shares == nil {
				used[id] = -1
			} else if used[id] >= 0 {
				used[id] += shares[id]
			}
		}
	}
	return used, nil
}

// Apply refunds before subtracting invoice shares. The remaining fee is the
// complement of the rounded fee already allocated by the amount-based flow.
func remainingInvoiceOrders(tx *gorm.DB, userID int, orders []*TopUp, selected bool) ([]*TopUp, error) {
	used, err := invoiceClaimedCents(tx, userID)
	if err != nil {
		return nil, err
	}
	for _, o := range orders {
		o.OriginalRechargeMoney = common.GetPointer(o.Money)
	}
	orders, err = adjustInvoiceOrdersForRefunds(tx, orders)
	if err != nil {
		return nil, err
	}
	available := orders[:0]
	for _, o := range orders {
		claimed := used[o.Id]
		if claimed == 0 {
			available = append(available, o)
			continue
		}
		gross, err := invoiceMoneyCents(o.Money)
		if err != nil {
			return nil, err
		}
		if claimed < 0 || claimed >= gross {
			if selected {
				return nil, ErrTicketInvoiceOrderDuplicate
			}
			continue
		}
		if o.CheckoutVersion == 1 {
			if gross != o.PaymentTotalCents || o.InvoiceTaxCents < 0 || o.InvoiceTaxCents >= gross || o.InvoiceNetCents != gross-o.InvoiceTaxCents {
				return nil, ErrTicketInvoiceOrderInvalid
			}
			o.PaymentTotalCents = gross - claimed
			o.InvoiceTaxCents -= refundProportionalCents(o.InvoiceTaxCents, claimed, gross)
			o.InvoiceNetCents = o.PaymentTotalCents - o.InvoiceTaxCents
		}
		o.Money = float64(gross-claimed) / 100
		available = append(available, o)
	}
	return available, nil
}

type invoiceAmountPlan struct {
	Orders []*TopUp
	IDs    []int
	Shares map[int]int64
	Quote  InvoiceTaxQuote
}

// Read only the user's payment and claim snapshots. No consumption-log replay.
// A zero target is a preview; creation always repeats the plan under the wallet lock.
func planInvoiceAmount(tx *gorm.DB, owner *User, config InvoiceTaxConfig, kind string, target int64) (invoiceAmountPlan, error) {
	plan := invoiceAmountPlan{Shares: map[int]int64{}, Quote: InvoiceTaxQuote{InvoiceType: kind, PrepaidOnly: true, VATRateBps: InvoiceVATRateBps}}
	if kind != "ordinary" && kind != "special" || target < 0 || target > 100000000000 {
		return plan, ErrInvoiceTaxInvalid
	}
	restricted := config.RestrictsInvoiceGroup(owner.Group)
	if restricted && config.InvoiceRestrictedGroupsBlockTickets {
		return plan, ErrTicketForbidden
	}
	used, err := invoiceClaimedCents(tx, owner.Id)
	if err != nil {
		return plan, err
	}
	var orders []*TopUp
	query := tx.Where("user_id = ? AND status = ?", owner.Id, common.TopUpStatusSuccess)
	if target == 0 {
		query = query.Select("id,user_id,money,invoice_type,checkout_version,payment_total_cents,invoice_net_cents,invoice_tax_cents,complete_time,payment_provider,payment_method,created_by")
	}
	if err := query.Order("create_time DESC, id DESC").Find(&orders).Error; err != nil {
		return plan, err
	}
	candidates := orders[:0]
	for _, o := range orders {
		if used[o.Id] < 0 {
			continue
		}
		legacy := (o.InvoiceType == "" || o.InvoiceType == "none") && !restricted && kind == "ordinary" && config.LegacyFreeOrdinaryEnabled && config.AllowsLegacyInvoice(o) && IsCNYInvoiceTopUp(o)
		if legacy || o.InvoiceType == kind && (o.CheckoutVersion == 1 || o.CheckoutVersion == 0 && IsCNYInvoiceTopUp(o)) {
			o.OriginalRechargeMoney = common.GetPointer(o.Money)
			candidates = append(candidates, o)
		}
	}
	orders, err = adjustInvoiceOrdersForRefunds(tx, candidates)
	if err != nil {
		return plan, err
	}
	for _, o := range orders {
		gross, err := invoiceMoneyCents(o.Money)
		fee := int64(0)
		if o.CheckoutVersion == 1 && o.InvoiceType == kind {
			gross, fee = o.PaymentTotalCents, o.InvoiceTaxCents
			if gross <= 0 || gross > 100000000000 || fee < 0 || fee >= gross || o.InvoiceNetCents != gross-fee {
				return plan, ErrTicketInvoiceOrderInvalid
			}
		} else if err != nil {
			return plan, err
		}
		available := gross - used[o.Id]
		if available <= 0 {
			continue
		}
		if target == 0 {
			plan.Quote.TotalCents = min(int64(100000000000), plan.Quote.TotalCents+available)
			continue
		}
		take := min(available, target-plan.Quote.TotalCents)
		partFee := refundProportionalCents(fee, used[o.Id]+take, gross) - refundProportionalCents(fee, used[o.Id], gross)
		o.Money = float64(take) / 100
		o.PaymentTotalCents, o.InvoiceTaxCents, o.InvoiceNetCents = take, partFee, take-partFee
		plan.Orders = append(plan.Orders, o)
		plan.IDs = append(plan.IDs, o.Id)
		plan.Shares[o.Id] = take
		plan.Quote.TotalCents += take
		plan.Quote.PrepaidTaxCents += partFee
		plan.Quote.PrepaidNetCents += take - partFee
		if plan.Quote.TotalCents == target {
			break
		}
	}
	if target > 0 && plan.Quote.TotalCents != target {
		return plan, ErrInvoiceTaxQuoteChanged
	}
	return plan, nil
}

func AvailableInvoiceCents(userID int, kind string) (int64, error) {
	var cents int64
	err := DB.Transaction(func(tx *gorm.DB) error {
		var owner User
		if err := tx.Select("id", commonGroupCol).First(&owner, userID).Error; err != nil {
			return err
		}
		config, err := GetInvoiceTaxConfig(tx)
		if err != nil {
			return err
		}
		plan, err := planInvoiceAmount(tx, &owner, config, kind, 0)
		cents = plan.Quote.TotalCents
		return err
	})
	return cents, err
}
