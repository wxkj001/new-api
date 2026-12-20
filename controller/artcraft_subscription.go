package controller

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

// ArtcraftSubscriptionPlans lists enabled plans without the dashboard's
// payment-compliance gate, in the shape the Artcraft pricing modal reads.
func ArtcraftSubscriptionPlans(c *gin.Context) {
	var plans []model.SubscriptionPlan
	if err := model.DB.Where("enabled = ?", true).Order("sort_order desc, id desc").Find(&plans).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	out := make([]gin.H, 0, len(plans))
	for i := range plans {
		p := plans[i]
		p.NormalizeDefaults()
		out = append(out, gin.H{
			"id":                       p.Id,
			"title":                    p.Title,
			"subtitle":                 p.Subtitle,
			"price_amount":             p.PriceAmount,
			"currency":                 "USD",
			"duration_unit":            p.DurationUnit,
			"duration_value":           p.DurationValue,
			"total_amount":             p.TotalAmount,
			"quota_reset_period":       p.QuotaResetPeriod,
			"allow_balance_pay":        p.AllowBalancePay != nil && *p.AllowBalancePay,
			"max_purchase_per_user":    p.MaxPurchasePerUser,
			"upgrade_group":            p.UpgradeGroup,
			"stripe_price_id":          p.StripePriceId,
			"creem_product_id":         p.CreemProductId,
			"waffo_pancake_product_id": p.WaffoPancakeProductId,
		})
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": out})
}

// ArtcraftSubscriptionPurchase buys a plan with the user's quota balance.
func ArtcraftSubscriptionPurchase(c *gin.Context) {
	var req struct {
		PlanId int `json:"plan_id"`
	}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil || req.PlanId <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err := model.PurchaseSubscriptionWithBalance(c.GetInt("id"), req.PlanId); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "insufficient balance") {
			c.JSON(http.StatusPaymentRequired, gin.H{"success": false, "message": err.Error()})
			return
		}
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}
