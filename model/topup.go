package model

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

type TopUp struct {
	InvoiceBonus              *InvoiceBonus `json:"invoice_bonus,omitempty" gorm:"-"`
	RefundGiftQuota           int64         `json:"-" gorm:"-"`
	CheckoutPolicyEffectiveAt int64         `json:"checkout_policy_effective_at" gorm:"type:bigint"`
	CheckoutUnitPrice         string        `json:"-" gorm:"type:text"`
	CheckoutQuotaPerUnit      string        `json:"-" gorm:"size:32"`
	CreatedBy                 int           `json:"-"`
	CheckoutVersion           int           `json:"checkout_version"`
	InvoiceType               string        `json:"invoice_type" gorm:"size:16"`
	InvoiceTaxMode            string        `json:"invoice_tax_mode" gorm:"size:16"`
	InvoiceRateBps            int           `json:"invoice_rate_bps"`
	InvoiceNetCents           int64         `json:"invoice_net_cents"`
	InvoiceTaxCents           int64         `json:"invoice_tax_cents"`
	PaymentTotalCents         int64         `json:"payment_total_cents"`
	CheckoutBaseQuota         int           `json:"checkout_base_quota"`
	CheckoutQuota             int           `json:"checkout_quota"`
	EpayCredentials           string        `json:"-" gorm:"type:text;<-:create"`
	CheckoutToken             string        `json:"-" gorm:"size:40"`
	CheckoutRequestID         *string       `json:"-" gorm:"size:48;uniqueIndex:,composite:checkout_request,priority:2"`
	CheckoutCreditAmount      string        `json:"checkout_credit_amount" gorm:"size:32"`
	Id                        int           `json:"id"`
	UserId                    int           `json:"user_id" gorm:"index;uniqueIndex:,composite:checkout_request,priority:1"`
	Amount                    int64         `json:"amount"`
	Money                     float64       `json:"money"`
	InvoiceAmountUnverified   bool          `json:"invoice_amount_unverified,omitempty" gorm:"-"`
	OriginalRechargeMoney     *float64      `json:"original_recharge_money,omitempty" gorm:"-"`
	QuotaGranted              int64         `json:"quota_granted" gorm:"default:0"`
	TradeNo                   string        `json:"trade_no" gorm:"unique;type:varchar(255);index"`
	PaymentMethod             string        `json:"payment_method" gorm:"type:varchar(50)"`
	PaymentProvider           string        `json:"payment_provider" gorm:"type:varchar(50);default:''"`
	CreateTime                int64         `json:"create_time"`
	CompleteTime              int64         `json:"complete_time"`
	Status                    string        `json:"status"`
	Source                    string        `json:"source" gorm:"type:varchar(50);default:''"`
	DiscountCodeId            int           `json:"discount_code_id" gorm:"default:0;index"`
	DiscountRate              int           `json:"discount_rate" gorm:"default:0"`

	// InvoiceStatus 是列表查询时按发票关联回填的展示字段（不落库）：
	// 0=未开票，InvoiceStatusPending=开票中，InvoiceStatusIssued=已开票。
	InvoiceStatus int `json:"invoice_status" gorm:"-"`
}

func (topUp *TopUp) BeforeCreate(tx *gorm.DB) error {
	// Legacy-mode orders retain the old invoice rules; advanced orders record eligibility.
	if topUp.InvoiceType == "" {
		config, err := GetInvoiceTaxConfig(tx)
		if err != nil {
			return err
		}
		if config.ModuleEnabled {
			topUp.InvoiceType = "none"
		}
	}
	return nil
}

type TopUpWithUsername struct {
	TopUp
	Username *string `json:"username,omitempty" gorm:"column:username"`
}

const (
	PaymentMethodStripe       = "stripe"
	PaymentMethodCreem        = "creem"
	PaymentMethodWaffo        = "waffo"
	PaymentMethodWaffoPancake = "waffo_pancake"
	PaymentMethodBalance      = "balance"
)

const (
	PaymentProviderEpay         = "epay"
	PaymentProviderStripe       = "stripe"
	PaymentProviderCreem        = "creem"
	PaymentProviderWaffo        = "waffo"
	PaymentProviderWaffoPancake = "waffo_pancake"
	PaymentProviderBalance      = "balance"
)

var (
	ErrPaymentMethodMismatch = errors.New("payment method mismatch")
	ErrTopUpNotFound         = errors.New("topup not found")
	ErrTopUpStatusInvalid    = errors.New("topup status invalid")
)

func (topUp *TopUp) Insert() error {
	var err error
	err = DB.Create(topUp).Error
	return err
}

func (topUp *TopUp) Update() error {
	var err error
	err = DB.Save(topUp).Error
	return err
}

func GetTopUpById(id int) *TopUp {
	var topUp *TopUp
	var err error
	err = DB.Where("id = ?", id).First(&topUp).Error
	if err != nil {
		return nil
	}
	return topUp
}

func GetTopUpByTradeNo(tradeNo string) *TopUp {
	var topUp *TopUp
	var err error
	err = DB.Where("trade_no = ?", tradeNo).First(&topUp).Error
	if err != nil {
		return nil
	}
	return topUp
}

func UpdatePendingTopUpStatus(tradeNo string, expectedPaymentProvider string, targetStatus string) error {
	if tradeNo == "" {
		return errors.New("未提供支付单号")
	}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	return DB.Transaction(func(tx *gorm.DB) error {
		topUp := &TopUp{}
		if err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(topUp).Error; err != nil {
			return ErrTopUpNotFound
		}
		if expectedPaymentProvider != "" && topUp.PaymentProvider != expectedPaymentProvider {
			return ErrPaymentMethodMismatch
		}
		if topUp.Status != common.TopUpStatusPending {
			return ErrTopUpStatusInvalid
		}

		topUp.Status = targetStatus
		return tx.Save(topUp).Error
	})
}

func Recharge(referenceId string, customerId string, callerIp string) (err error) {
	if referenceId == "" {
		return errors.New("未提供支付单号")
	}

	var quotaToAdd, bonus int
	topUp := &TopUp{}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	err = DB.Transaction(func(tx *gorm.DB) error {
		err := lockForUpdate(tx).Where(refCol+" = ?", referenceId).First(topUp).Error
		if err != nil {
			return errors.New("充值订单不存在")
		}

		if topUp.PaymentProvider != PaymentProviderStripe {
			return ErrPaymentMethodMismatch
		}

		if topUp.Status != common.TopUpStatusPending && topUp.Status != common.TopUpStatusExpired {
			return errors.New("充值订单状态错误")
		}

		if topUp.Status == common.TopUpStatusExpired {
			common.SysLog(fmt.Sprintf("late payment for expired topup: trade_no=%s discount_code_id=%d", topUp.TradeNo, topUp.DiscountCodeId))
		}
		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess
		if math.IsNaN(topUp.Money) || math.IsInf(topUp.Money, 0) || math.IsNaN(common.QuotaPerUnit) || math.IsInf(common.QuotaPerUnit, 0) || common.QuotaPerUnit <= 0 {
			return ErrInvoiceTaxInvalid
		}
		quotaToAdd, err = common.RechargeQuotaFromDecimal(decimal.NewFromFloat(topUp.Money).Mul(decimal.NewFromFloat(common.QuotaPerUnit)))
		if err != nil {
			return err
		}
		topUp.QuotaGranted = int64(quotaToAdd)
		if err := tx.Save(topUp).Error; err != nil {
			return err
		}
		bonus, err = grantDiscountCodeBonusTx(tx, topUp)
		if err != nil {
			return err
		}
		if bonus < 0 || quotaToAdd > math.MaxInt-bonus {
			return ErrInvoiceTaxInvalid
		}
		result := tx.Model(&User{}).Where("id = ? AND quota <= ?", topUp.UserId, math.MaxInt-quotaToAdd-bonus).Updates(map[string]interface{}{"stripe_customer": customerId, "quota": gorm.Expr("quota + ?", quotaToAdd+bonus)})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrInvoiceTaxInvalid
		}

		return nil
	})

	if err != nil {
		common.SysError("topup failed: " + err.Error())
		return errors.New("充值失败，请稍后重试")
	}
	if err := invalidateUserCache(topUp.UserId); err != nil {
		common.SysError("failed to invalidate user cache after Stripe topup: " + err.Error())
	}

	RecordTopupLog(topUp.UserId, fmt.Sprintf("使用在线充值成功，充值金额: %v，支付金额：%d", logger.FormatQuota(quotaToAdd), topUp.Amount), callerIp, topUp.PaymentMethod, PaymentMethodStripe)
	GrantTopUpCommission(topUp, false)
	recordDiscountCodeBonus(topUp, bonus)

	return nil
}

// searchTopUpCountHardLimit 搜索充值记录时 COUNT 的安全上限，
// 防止对超大表执行无界 COUNT 触发 DoS。
const searchTopUpCountHardLimit = 10000

// TopUpFilter holds optional filter conditions for topup queries.
type TopUpFilter struct {
	Keyword       string
	Status        string
	PaymentMethod string
	InvoiceType   string
	StartTime     int64
	EndTime       int64

	ExcludeSources []string
}

// attachTopUpInvoiceStatus 为当前页的充值记录回填开票状态：订单被
// 开票中/已开票的发票覆盖时标记对应状态，其余保持 0（未开票）。
// TopUpOrderIds 是 JSON 数组文本、无法 SQL JOIN，沿用
// invoiceClaimedCents 的 Go 侧展开方式；这是纯展示字段，
// 单张发票解析失败只记日志跳过，不让列表整体失败。
func attachTopUpInvoiceStatus(tx *gorm.DB, topups []*TopUp) error {
	if len(topups) == 0 {
		return nil
	}
	userIdSet := make(map[int]struct{}, len(topups))
	userIds := make([]int, 0, len(topups))
	for _, topup := range topups {
		if _, ok := userIdSet[topup.UserId]; ok {
			continue
		}
		userIdSet[topup.UserId] = struct{}{}
		userIds = append(userIds, topup.UserId)
	}

	var invoices []*TicketInvoice
	if err := activeInvoiceOrders(tx).Model(&TicketInvoice{}).
		Select("user_id, top_up_order_ids, invoice_status").
		Where("user_id IN ? AND invoice_status IN ?", userIds,
			[]int{InvoiceStatusPending, InvoiceStatusIssued}).
		Find(&invoices).Error; err != nil {
		return err
	}

	orderStatus := make(map[int]int)
	for _, invoice := range invoices {
		orderIds, err := invoice.GetTopUpOrderIDs()
		if err != nil {
			common.SysError(fmt.Sprintf("failed to parse invoice order ids (invoice user %d): %s", invoice.UserId, err.Error()))
			continue
		}
		for _, orderId := range orderIds {
			// 活跃发票之间不会共享订单；防御性地让已开票优先于开票中
			if existing, ok := orderStatus[orderId]; ok && existing == InvoiceStatusIssued {
				continue
			}
			orderStatus[orderId] = invoice.InvoiceStatus
		}
	}

	for _, topup := range topups {
		if status, ok := orderStatus[topup.Id]; ok {
			topup.InvoiceStatus = status
		}
	}
	return nil
}

// GetUserTopUps 查询某用户的充值记录（分页 + COUNT 上限防 DoS）。
func GetUserTopUps(userId int, filter TopUpFilter, pageInfo *common.PageInfo) (topups []*TopUp, total int64, err error) {
	tx := DB.Begin()
	if tx.Error != nil {
		return nil, 0, tx.Error
	}
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()

	topups = make([]*TopUp, 0)
	query := tx.Model(&TopUp{}).Where("user_id = ?", userId)
	query, err = applyTopUpQueryFilters(query, filter)
	if err != nil {
		tx.Rollback()
		return nil, 0, err
	}

	if err = query.Session(&gorm.Session{}).Limit(searchTopUpCountHardLimit).Count(&total).Error; err != nil {
		tx.Rollback()
		common.SysError("failed to count user topups: " + err.Error())
		return nil, 0, errors.New("查询充值记录失败")
	}

	if err = query.Order("id desc").Limit(pageInfo.GetPageSize()).Offset(pageInfo.GetStartIdx()).Find(&topups).Error; err != nil {
		tx.Rollback()
		common.SysError("failed to query user topups: " + err.Error())
		return nil, 0, errors.New("查询充值记录失败")
	}

	if err = attachTopUpInvoiceStatus(tx, topups); err != nil {
		tx.Rollback()
		common.SysError("failed to attach invoice status: " + err.Error())
		return nil, 0, errors.New("查询充值记录失败")
	}

	if err = tx.Commit().Error; err != nil {
		return nil, 0, err
	}
	return topups, total, nil
}

// GetAllTopUps 获取全平台的充值记录（管理员使用，不限制时间窗口）
func GetAllTopUps(filter TopUpFilter, pageInfo *common.PageInfo) (topups []*TopUp, total int64, err error) {
	tx := DB.Begin()
	if tx.Error != nil {
		return nil, 0, tx.Error
	}
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()

	topups = make([]*TopUp, 0)
	query := tx.Model(&TopUp{})
	query, err = applyTopUpQueryFilters(query, filter)
	if err != nil {
		tx.Rollback()
		return nil, 0, err
	}

	if err = query.Session(&gorm.Session{}).Limit(searchTopUpCountHardLimit).Count(&total).Error; err != nil {
		tx.Rollback()
		common.SysError("failed to count topups: " + err.Error())
		return nil, 0, errors.New("查询充值记录失败")
	}

	if err = query.Order("id desc").Limit(pageInfo.GetPageSize()).Offset(pageInfo.GetStartIdx()).Find(&topups).Error; err != nil {
		tx.Rollback()
		common.SysError("failed to query topups: " + err.Error())
		return nil, 0, errors.New("查询充值记录失败")
	}

	if err = attachTopUpInvoiceStatus(tx, topups); err != nil {
		tx.Rollback()
		common.SysError("failed to attach invoice status: " + err.Error())
		return nil, 0, errors.New("查询充值记录失败")
	}

	if err = tx.Commit().Error; err != nil {
		return nil, 0, err
	}
	return topups, total, nil
}

// GetAllTopUpsWithUsername 管理员获取充值记录，LEFT JOIN users 取 username
func GetAllTopUpsWithUsername(filter TopUpFilter, pageInfo *common.PageInfo) (topups []*TopUpWithUsername, total int64, err error) {
	tx := DB.Begin()
	if tx.Error != nil {
		return nil, 0, tx.Error
	}
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()

	topups = make([]*TopUpWithUsername, 0)
	needJoin := filter.Keyword != "" && !isNumericString(filter.Keyword)

	countQuery := tx.Model(&TopUp{})
	if needJoin {
		countQuery = countQuery.Joins("LEFT JOIN users ON users.id = top_ups.user_id")
	}
	countQuery, err = applyTopUpAdminFilters(countQuery, filter)
	if err != nil {
		tx.Rollback()
		return nil, 0, err
	}

	if err = countQuery.Session(&gorm.Session{}).Limit(searchTopUpCountHardLimit).Count(&total).Error; err != nil {
		tx.Rollback()
		common.SysError("failed to count topups: " + err.Error())
		return nil, 0, errors.New("查询充值记录失败")
	}

	dataQuery := tx.Model(&TopUp{}).
		Select("top_ups.*, users.username AS username").
		Joins("LEFT JOIN users ON users.id = top_ups.user_id")
	dataQuery, err = applyTopUpAdminFilters(dataQuery, filter)
	if err != nil {
		tx.Rollback()
		return nil, 0, err
	}

	if err = dataQuery.Order("top_ups.id desc").Limit(pageInfo.GetPageSize()).Offset(pageInfo.GetStartIdx()).Find(&topups).Error; err != nil {
		tx.Rollback()
		common.SysError("failed to query topups: " + err.Error())
		return nil, 0, errors.New("查询充值记录失败")
	}

	plainTopups := make([]*TopUp, len(topups))
	for i := range topups {
		plainTopups[i] = &topups[i].TopUp
	}
	if err = attachTopUpInvoiceStatus(tx, plainTopups); err != nil {
		tx.Rollback()
		common.SysError("failed to attach invoice status: " + err.Error())
		return nil, 0, errors.New("查询充值记录失败")
	}

	if err = tx.Commit().Error; err != nil {
		return nil, 0, err
	}
	return topups, total, nil
}

func isNumericString(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil
}

// applyTopUpAdminFilters 管理员查询：keyword 搜索 trade_no / user_id / username
func applyTopUpAdminFilters(query *gorm.DB, filter TopUpFilter) (*gorm.DB, error) {
	if filter.PaymentMethod != "" {
		query = query.Where("top_ups.payment_method = ?", filter.PaymentMethod)
	}
	if filter.InvoiceType != "" {
		if filter.InvoiceType != "ordinary" && filter.InvoiceType != "special" && filter.InvoiceType != "none" {
			return query, ErrInvoiceTaxInvalid
		}
		query = query.Where("top_ups.invoice_type = ?", filter.InvoiceType)
	}
	if filter.Keyword != "" {
		pattern, err := sanitizeLikePattern(filter.Keyword)
		if err != nil {
			return query, err
		}
		if !strings.Contains(pattern, "%") {
			pattern = "%" + pattern + "%"
		}
		if uid, parseErr := strconv.Atoi(filter.Keyword); parseErr == nil {
			query = query.Where("(top_ups.trade_no LIKE ? ESCAPE '!' OR top_ups.user_id = ?)", pattern, uid)
		} else {
			query = query.Where("(top_ups.trade_no LIKE ? ESCAPE '!' OR users.username LIKE ? ESCAPE '!')", pattern, pattern)
		}
	}
	if filter.Status != "" {
		query = query.Where("top_ups.status = ?", filter.Status)
	}
	if filter.StartTime > 0 {
		query = query.Where("top_ups.create_time >= ?", filter.StartTime)
	}
	if filter.EndTime > 0 {
		query = query.Where("top_ups.create_time <= ?", filter.EndTime)
	}
	return query, nil
}

// applyTopUpQueryFilters applies keyword / status / time range filters to a GORM query.
func applyTopUpQueryFilters(query *gorm.DB, filter TopUpFilter) (*gorm.DB, error) {
	if filter.PaymentMethod != "" {
		query = query.Where("payment_method = ?", filter.PaymentMethod)
	}
	if filter.Keyword != "" {
		pattern, err := sanitizeLikePattern(filter.Keyword)
		if err != nil {
			return query, err
		}
		query = query.Where("trade_no LIKE ? ESCAPE '!'", pattern)
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	if filter.StartTime > 0 {
		query = query.Where("create_time >= ?", filter.StartTime)
	}
	if filter.EndTime > 0 {
		query = query.Where("create_time <= ?", filter.EndTime)
	}
	if len(filter.ExcludeSources) > 0 {
		query = query.Where("(source IS NULL OR source NOT IN ?)", filter.ExcludeSources)
	}
	return query, nil
}

// ManualCompleteTopUp 管理员手动完成订单并给用户充值
func ManualCompleteTopUp(tradeNo string, callerIp string) error {
	if tradeNo == "" {
		return errors.New("未提供订单号")
	}
	var checkout TopUp
	if err := DB.Where("trade_no = ?", tradeNo).Take(&checkout).Error; err != nil {
		return err
	}
	if checkout.CheckoutVersion == 1 {
		order, credited, err := CompleteEpayCheckout(tradeNo, checkout.PaymentMethod, checkout.PaymentTotalCents)
		if err == nil && credited > 0 {
			RecordTopupLog(order.UserId, fmt.Sprintf("管理员补单成功，充值金额: %v，支付金额：%f", logger.FormatQuota(credited), order.Money), callerIp, order.PaymentMethod, "admin")
			GrantTopUpCommission(order, true)
		}
		return err
	}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	var userId int
	var quotaToAdd int
	var payMoney float64
	var paymentMethod string
	var topUpForCommission *TopUp

	err := DB.Transaction(func(tx *gorm.DB) error {
		topUp := &TopUp{}
		// 行级锁，避免并发补单
		if err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(topUp).Error; err != nil {
			return errors.New("充值订单不存在")
		}

		// 幂等处理：已成功直接返回
		if topUp.Status == common.TopUpStatusSuccess {
			return nil
		}

		if topUp.Status != common.TopUpStatusPending {
			return errors.New("订单状态不是待支付，无法补单")
		}

		// 计算应充值额度：
		// - Stripe 订单：Money 代表经分组倍率换算后的美元数量，直接 * QuotaPerUnit
		// - 其他订单（如易支付）：Amount 为美元数量，* QuotaPerUnit
		var quotaErr error
		if topUp.PaymentProvider == PaymentProviderStripe {
			dQuotaPerUnit := decimal.NewFromFloat(common.QuotaPerUnit)
			quotaToAdd, quotaErr = common.RechargeQuotaFromDecimal(decimal.NewFromFloat(topUp.Money).Mul(dQuotaPerUnit))
		} else {
			dAmount := decimal.NewFromInt(topUp.Amount)
			dQuotaPerUnit := decimal.NewFromFloat(common.QuotaPerUnit)
			quotaToAdd, quotaErr = common.RechargeQuotaFromDecimal(dAmount.Mul(dQuotaPerUnit))
		}
		if quotaErr != nil || quotaToAdd <= 0 {
			return errors.New("无效的充值额度")
		}

		// 标记完成
		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess
		topUp.QuotaGranted = int64(quotaToAdd)
		if err := tx.Save(topUp).Error; err != nil {
			return err
		}

		// 增加用户额度（立即写库，保持一致性）
		result := tx.Model(&User{}).Where("id = ? AND quota <= ?", topUp.UserId, math.MaxInt64-int64(quotaToAdd)).Update("quota", gorm.Expr("quota + ?", quotaToAdd))
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrInvoiceTaxInvalid
		}

		userId = topUp.UserId
		payMoney = topUp.Money
		paymentMethod = topUp.PaymentMethod
		topUpForCommission = topUp
		return nil
	})

	if err != nil {
		return err
	}
	if quotaToAdd > 0 {
		if err := invalidateUserCache(userId); err != nil {
			common.SysError("failed to invalidate user cache after manual topup: " + err.Error())
		}
	}

	// 事务外记录日志，避免阻塞
	RecordTopupLog(userId, fmt.Sprintf("管理员补单成功，充值金额: %v，支付金额：%f", logger.FormatQuota(quotaToAdd), payMoney), callerIp, paymentMethod, "admin")
	if topUpForCommission != nil {
		GrantTopUpCommission(topUpForCommission, true)
	}
	return nil
}
func RechargeCreem(referenceId string, customerEmail string, customerName string, callerIp string) (err error) {
	if referenceId == "" {
		return errors.New("未提供支付单号")
	}

	var quota int64
	topUp := &TopUp{}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	err = DB.Transaction(func(tx *gorm.DB) error {
		err := lockForUpdate(tx).Where(refCol+" = ?", referenceId).First(topUp).Error
		if err != nil {
			return errors.New("充值订单不存在")
		}

		if topUp.PaymentProvider != PaymentProviderCreem {
			return ErrPaymentMethodMismatch
		}

		if topUp.Status != common.TopUpStatusPending {
			return errors.New("充值订单状态错误")
		}

		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess

		// Creem 直接使用 Amount 作为充值额度（整数）
		quota = topUp.Amount
		topUp.QuotaGranted = quota
		if err := tx.Save(topUp).Error; err != nil {
			return err
		}

		// 构建更新字段，优先使用邮箱，如果邮箱为空则使用用户名
		updateFields := map[string]interface{}{
			"quota": gorm.Expr("quota + ?", quota),
		}

		// 如果有客户邮箱，尝试更新用户邮箱（仅当用户邮箱为空时）
		if customerEmail != "" {
			// 先检查用户当前邮箱是否为空
			var user User
			err = tx.Where("id = ?", topUp.UserId).First(&user).Error
			if err != nil {
				return err
			}

			// 如果用户邮箱为空，则更新为支付时使用的邮箱
			if user.Email == "" {
				updateFields["email"] = customerEmail
			}
		}

		err = tx.Model(&User{}).Where("id = ?", topUp.UserId).Updates(updateFields).Error
		if err != nil {
			return err
		}

		return nil
	})

	if err != nil {
		common.SysError("creem topup failed: " + err.Error())
		return errors.New("充值失败，请稍后重试")
	}
	if quota > 0 {
		if err := invalidateUserCache(topUp.UserId); err != nil {
			common.SysError("failed to invalidate user cache after Creem topup: " + err.Error())
		}
	}

	RecordTopupLog(topUp.UserId, fmt.Sprintf("使用Creem充值成功，充值额度: %v，支付金额：%.2f", quota, topUp.Money), callerIp, topUp.PaymentMethod, PaymentMethodCreem)
	GrantTopUpCommission(topUp, false)

	return nil
}

// RechargeEpay completes an Epay top-up and credits the user's quota in one
// transaction. The returned quota is zero for an already-successful callback,
// allowing the caller to keep post-commit notifications idempotent.
func RechargeEpay(tradeNo string, paymentMethod string) (*TopUp, int, error) {
	if tradeNo == "" {
		return nil, 0, errors.New("未提供支付单号")
	}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	topUp := &TopUp{}
	quotaToAdd := 0
	bonus := 0
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(topUp).Error; err != nil {
			topUp = nil
			return ErrTopUpNotFound
		}
		if topUp.PaymentProvider != PaymentProviderEpay {
			return ErrPaymentMethodMismatch
		}
		if topUp.CheckoutVersion != 0 {
			return ErrPaymentMethodMismatch
		}
		if topUp.Status == common.TopUpStatusSuccess {
			return nil
		}
		if topUp.Status != common.TopUpStatusPending && topUp.Status != common.TopUpStatusExpired {
			return ErrTopUpStatusInvalid
		}

		if topUp.PaymentMethod != paymentMethod {
			topUp.PaymentMethod = paymentMethod
		}
		dQuotaPerUnit := decimal.NewFromFloat(common.QuotaPerUnit)
		var quotaErr error
		if topUp.DiscountCodeId > 0 {
			quotaToAdd, quotaErr = common.RechargeQuotaFromDecimal(decimal.NewFromFloat(topUp.Money).Mul(dQuotaPerUnit))
		} else {
			quotaToAdd, quotaErr = common.RechargeQuotaFromDecimal(decimal.NewFromInt(topUp.Amount).Mul(dQuotaPerUnit))
		}
		if quotaErr != nil || quotaToAdd <= 0 {
			return errors.New("无效的充值额度")
		}

		if topUp.Status == common.TopUpStatusExpired {
			common.SysLog(fmt.Sprintf("late payment for expired topup: trade_no=%s discount_code_id=%d", topUp.TradeNo, topUp.DiscountCodeId))
		}
		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess
		topUp.QuotaGranted = int64(quotaToAdd)
		if err := tx.Save(topUp).Error; err != nil {
			return err
		}
		var err error
		bonus, err = grantDiscountCodeBonusTx(tx, topUp)
		if err != nil {
			return err
		}
		if bonus < 0 || int64(quotaToAdd) > math.MaxInt64-int64(bonus) {
			return ErrInvoiceTaxInvalid
		}
		result := tx.Model(&User{}).
			Where("id = ? AND quota <= ?", topUp.UserId, int64(math.MaxInt64)-int64(quotaToAdd)-int64(bonus)).
			Update("quota", gorm.Expr("quota + ?", int64(quotaToAdd)+int64(bonus)))
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errors.New("用户不存在")
		}
		return nil
	})
	if err == nil && quotaToAdd > 0 {
		if cacheErr := invalidateUserCache(topUp.UserId); cacheErr != nil {
			common.SysError(fmt.Sprintf("epay topup cache invalidation failed: user_id=%d error=%v", topUp.UserId, cacheErr))
		}
		recordDiscountCodeBonus(topUp, bonus)
	}
	return topUp, quotaToAdd, err
}

func RechargeWaffo(tradeNo string, callerIp string) (err error) {
	if tradeNo == "" {
		return errors.New("未提供支付单号")
	}

	var quotaToAdd, bonus int
	topUp := &TopUp{}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	err = DB.Transaction(func(tx *gorm.DB) error {
		err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(topUp).Error
		if err != nil {
			return errors.New("充值订单不存在")
		}

		if topUp.PaymentProvider != PaymentProviderWaffo {
			return ErrPaymentMethodMismatch
		}

		if topUp.Status == common.TopUpStatusSuccess {
			return nil // 幂等：已成功直接返回
		}

		if topUp.Status != common.TopUpStatusPending && topUp.Status != common.TopUpStatusExpired {
			return errors.New("充值订单状态错误")
		}

		if math.IsNaN(topUp.Money) || math.IsInf(topUp.Money, 0) || math.IsNaN(common.QuotaPerUnit) || math.IsInf(common.QuotaPerUnit, 0) || common.QuotaPerUnit <= 0 {
			return ErrInvoiceTaxInvalid
		}
		dQuotaPerUnit := decimal.NewFromFloat(common.QuotaPerUnit)
		if topUp.DiscountCodeId > 0 {
			quotaToAdd, err = common.RechargeQuotaFromDecimal(decimal.NewFromFloat(topUp.Money).Mul(dQuotaPerUnit))
		} else {
			quotaToAdd, err = common.RechargeQuotaFromDecimal(decimal.NewFromInt(topUp.Amount).Mul(dQuotaPerUnit))
		}
		if err != nil || quotaToAdd <= 0 {
			return errors.New("无效的充值额度")
		}

		if topUp.Status == common.TopUpStatusExpired {
			common.SysLog(fmt.Sprintf("late payment for expired topup: trade_no=%s discount_code_id=%d", topUp.TradeNo, topUp.DiscountCodeId))
		}
		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess
		topUp.QuotaGranted = int64(quotaToAdd)
		if err := tx.Save(topUp).Error; err != nil {
			return err
		}

		bonus, err = grantDiscountCodeBonusTx(tx, topUp)
		if err != nil {
			return err
		}
		if bonus < 0 || quotaToAdd > math.MaxInt-bonus {
			return ErrInvoiceTaxInvalid
		}
		result := tx.Model(&User{}).Where("id = ? AND quota <= ?", topUp.UserId, math.MaxInt-quotaToAdd-bonus).Update("quota", gorm.Expr("quota + ?", quotaToAdd+bonus))
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrInvoiceTaxInvalid
		}

		return nil
	})

	if err != nil {
		common.SysError("waffo topup failed: " + err.Error())
		return errors.New("充值失败，请稍后重试")
	}
	if quotaToAdd > 0 {
		if err := invalidateUserCache(topUp.UserId); err != nil {
			common.SysError("failed to invalidate user cache after Waffo topup: " + err.Error())
		}
	}

	if quotaToAdd > 0 {
		RecordTopupLog(topUp.UserId, fmt.Sprintf("Waffo充值成功，充值额度: %v，支付金额: %.2f", logger.FormatQuota(quotaToAdd), topUp.Money), callerIp, topUp.PaymentMethod, PaymentMethodWaffo)
		GrantTopUpCommission(topUp, false)
		recordDiscountCodeBonus(topUp, bonus)
	}

	return nil
}

func RechargeWaffoPancake(tradeNo string) (err error) {
	if tradeNo == "" {
		return errors.New("未提供支付单号")
	}

	var quotaToAdd, bonus int
	topUp := &TopUp{}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	err = DB.Transaction(func(tx *gorm.DB) error {
		err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(topUp).Error
		if err != nil {
			return errors.New("充值订单不存在")
		}

		if topUp.PaymentProvider != PaymentProviderWaffoPancake {
			return ErrPaymentMethodMismatch
		}

		if topUp.Status == common.TopUpStatusSuccess {
			return nil
		}

		if topUp.Status != common.TopUpStatusPending && topUp.Status != common.TopUpStatusExpired {
			return errors.New("充值订单状态错误")
		}

		if math.IsNaN(topUp.Money) || math.IsInf(topUp.Money, 0) || math.IsNaN(common.QuotaPerUnit) || math.IsInf(common.QuotaPerUnit, 0) || common.QuotaPerUnit <= 0 {
			return ErrInvoiceTaxInvalid
		}
		if topUp.DiscountCodeId > 0 {
			quotaToAdd, err = common.RechargeQuotaFromDecimal(decimal.NewFromFloat(topUp.Money).Mul(decimal.NewFromFloat(common.QuotaPerUnit)))
		} else {
			quotaToAdd, err = common.RechargeQuotaFromDecimal(decimal.NewFromInt(topUp.Amount).Mul(decimal.NewFromFloat(common.QuotaPerUnit)))
		}
		if err != nil || quotaToAdd <= 0 {
			return errors.New("无效的充值额度")
		}

		if topUp.Status == common.TopUpStatusExpired {
			common.SysLog(fmt.Sprintf("late payment for expired topup: trade_no=%s discount_code_id=%d", topUp.TradeNo, topUp.DiscountCodeId))
		}
		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess
		topUp.QuotaGranted = int64(quotaToAdd)
		if err := tx.Save(topUp).Error; err != nil {
			return err
		}

		bonus, err = grantDiscountCodeBonusTx(tx, topUp)
		if err != nil {
			return err
		}
		if bonus < 0 || quotaToAdd > math.MaxInt-bonus {
			return ErrInvoiceTaxInvalid
		}
		result := tx.Model(&User{}).Where("id = ? AND quota <= ?", topUp.UserId, math.MaxInt-quotaToAdd-bonus).Update("quota", gorm.Expr("quota + ?", quotaToAdd+bonus))
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrInvoiceTaxInvalid
		}

		return nil
	})

	if err != nil {
		common.SysError("waffo pancake topup failed: " + err.Error())
		return errors.New("充值失败，请稍后重试")
	}
	if quotaToAdd > 0 {
		if err := invalidateUserCache(topUp.UserId); err != nil {
			common.SysError("failed to invalidate user cache after Waffo Pancake topup: " + err.Error())
		}
	}

	if quotaToAdd > 0 {
		RecordLog(topUp.UserId, LogTypeTopup, fmt.Sprintf("Waffo Pancake充值成功，充值额度: %v，支付金额: %.2f", logger.FormatQuota(quotaToAdd), topUp.Money))
		GrantTopUpCommission(topUp, false)
		recordDiscountCodeBonus(topUp, bonus)
	}

	return nil
}

func GetUserTotalTopUpQuota(userId int) (int64, error) {
	var total int64
	err := DB.Model(&TopUp{}).
		Where("user_id = ? AND status = ?", userId, common.TopUpStatusSuccess).
		Select("COALESCE(SUM(quota_granted), 0)").
		Scan(&total).Error
	if err != nil {
		return 0, err
	}
	return total, nil
}

func GetUserPaymentTopUpQuota(userId int) (int64, error) {
	var total int64
	err := DB.Model(&TopUp{}).
		Where("user_id = ? AND status = ? AND (source IS NULL OR source = '' OR source != ?)",
			userId, common.TopUpStatusSuccess, "discount_bonus").
		Select("COALESCE(SUM(quota_granted), 0)").
		Scan(&total).Error
	if err != nil {
		return 0, err
	}
	return total, nil
}

func GetUserBonusTopUpQuota(userId int) (int64, error) {
	var total int64
	err := DB.Model(&TopUp{}).
		Where("user_id = ? AND status = ? AND source = ?",
			userId, common.TopUpStatusSuccess, "discount_bonus").
		Select("COALESCE(SUM(quota_granted), 0)").
		Scan(&total).Error
	if err != nil {
		return 0, err
	}
	return total, nil
}

// grantDiscountCodeBonusTx runs while the main order is locked, before crediting the balance.
func grantDiscountCodeBonusTx(tx *gorm.DB, topUp *TopUp) (int, error) {
	if topUp.DiscountCodeId <= 0 || topUp.QuotaGranted <= 0 {
		return 0, nil
	}
	rate := topUp.DiscountRate
	if rate == 0 {
		var dc DiscountCode
		if err := tx.Unscoped().First(&dc, topUp.DiscountCodeId).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				common.SysLog(fmt.Sprintf("discount code missing for topup bonus: trade_no=%s discount_code_id=%d", topUp.TradeNo, topUp.DiscountCodeId))
				return 0, nil
			}
			return 0, err
		}
		rate = dc.DiscountRate
	}
	if rate <= 0 || rate >= 100 {
		return 0, nil
	}

	bonusTradeNo := topUp.TradeNo + "_bonus"

	var bonusQuota int
	if topUp.CheckoutVersion == 1 {
		if topUp.CheckoutBaseQuota < 0 || topUp.CheckoutQuota < topUp.CheckoutBaseQuota {
			return 0, ErrInvoiceTaxInvalid
		}
		bonusQuota = topUp.CheckoutQuota - topUp.CheckoutBaseQuota
	} else {
		dPaid := decimal.NewFromInt(topUp.QuotaGranted)
		dRate := decimal.NewFromInt(int64(rate))
		dHundred := decimal.NewFromInt(100)
		var err error
		bonusQuota, err = common.WalletQuotaFromDecimal(dPaid.Mul(dHundred).Div(dRate).Sub(dPaid))
		if err != nil {
			return 0, err
		}
	}
	if bonusQuota <= 0 {
		return 0, nil
	}

	bonusTopUp := &TopUp{
		UserId:          topUp.UserId,
		Amount:          0,
		Money:           0,
		QuotaGranted:    int64(bonusQuota),
		TradeNo:         bonusTradeNo,
		PaymentMethod:   "discount_bonus",
		PaymentProvider: "discount_code",
		Source:          "discount_bonus",
		DiscountCodeId:  topUp.DiscountCodeId,
		DiscountRate:    topUp.DiscountRate,
		CreateTime:      common.GetTimestamp(),
		CompleteTime:    common.GetTimestamp(),
		Status:          common.TopUpStatusSuccess,
	}
	if err := tx.Create(bonusTopUp).Error; err != nil {
		return 0, err
	}
	return bonusQuota, nil
}

// recordDiscountCodeBonus records display-only metadata after the credit transaction commits.
func recordDiscountCodeBonus(topUp *TopUp, bonusQuota int) {
	if bonusQuota <= 0 {
		return
	}
	if err := RecordDiscountCodeUsage(topUp.DiscountCodeId, topUp.UserId, topUp.Id); err != nil {
		common.SysError("failed to record discount code usage: " + err.Error())
	}
	if err := DB.Unscoped().Model(&DiscountCode{}).Where("id = ?", topUp.DiscountCodeId).
		Update("used_count", gorm.Expr("used_count + 1")).Error; err != nil {
		common.SysError("failed to update discount code used count: " + err.Error())
	}

	RecordLog(topUp.UserId, LogTypeTopup, fmt.Sprintf("折扣码赠金 %s，折扣码ID %d", logger.FormatQuota(bonusQuota), topUp.DiscountCodeId))
}
