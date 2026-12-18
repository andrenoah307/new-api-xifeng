package middleware

import (
	"errors"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"net/http"
)

func RefundLiability() gin.HandlerFunc {
	return func(c *gin.Context) {
		liability, err := model.BeginRefundLiabilityContext(c.Request.Context(), c.GetInt("id"), common.GetContextKeyString(c, common.RequestIdKey))
		if err != nil {
			if c.Request.Context().Err() != nil {
				c.Abort()
				return
			}
			if errors.Is(err, model.ErrRefundConsumptionFrozen) {
				c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"type": "refund_settlement_guard", "message": err.Error()}})
				return
			}
			common.SysError("refund settlement registration unavailable: " + err.Error())
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"type": "service_unavailable", "message": "Service temporarily unavailable. Please try again later."}})
			return
		}
		c.Set(common.RefundLiabilityContextKey, liability)
		// A panic leaves durable evidence for reconciliation.
		c.Next()
		if !liability.Failed.Load() {
			model.FinishRefundLiabilityRequest(liability.ID)
		}
	}
}
