package controller

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"

	"github.com/gin-gonic/gin"
)

type SubscriptionXunhupayPayRequest struct {
	PlanId        int    `json:"plan_id"`
	PaymentMethod string `json:"payment_method"` // xunhupay_alipay | xunhupay_wxpay
}

func SubscriptionRequestXunhupayPay(c *gin.Context) {
	if !requirePaymentCompliance(c) {
		return
	}

	var req SubscriptionXunhupayPayRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.PlanId <= 0 {
		common.ApiErrorMsg(c, "参数错误")
		return
	}

	// Validate payment method
	if req.PaymentMethod != model.PaymentMethodXunhupayAlipay && req.PaymentMethod != model.PaymentMethodXunhupayWxpay {
		common.ApiErrorMsg(c, "支付方式不存在")
		return
	}

	plan, err := model.GetSubscriptionPlanById(req.PlanId)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !plan.Enabled {
		common.ApiErrorMsg(c, "套餐未启用")
		return
	}
	if plan.PriceAmount < 0.01 {
		common.ApiErrorMsg(c, "套餐金额过低")
		return
	}

	appId, appSecret := getXunhupayCredentials(req.PaymentMethod)
	if appId == "" || appSecret == "" {
		common.ApiErrorMsg(c, "该支付方式未配置")
		return
	}

	userId := c.GetInt("id")
	if plan.MaxPurchasePerUser > 0 {
		count, err := model.CountUserSubscriptionsByPlan(userId, plan.Id)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		if count >= int64(plan.MaxPurchasePerUser) {
			common.ApiErrorMsg(c, "已达到该套餐购买上限")
			return
		}
	}

	gatewayUrl := setting.XunhupayApiAddress
	if gatewayUrl == "" {
		gatewayUrl = "https://api.xunhupay.com/payment/do.html"
	}

	notifyUrl := service.GetCallbackAddress() + "/api/xunhupay/webhook"
	if setting.XunhupayNotifyUrl != "" {
		notifyUrl = strings.TrimRight(setting.XunhupayNotifyUrl, "/") + "/api/xunhupay/webhook"
	}
	returnUrl := paymentReturnPath("/wallet?pay=success")
	if setting.XunhupayReturnUrl != "" {
		returnUrl = strings.TrimRight(setting.XunhupayReturnUrl, "/") + "/wallet?pay=success"
	}

	tradeNo := fmt.Sprintf("XHSUB%dNO%s", userId, fmt.Sprintf("%s%d", common.GetRandomString(6), time.Now().Unix()))

	params := map[string]string{
		"version":        "1.1",
		"appid":          appId,
		"trade_order_id": tradeNo,
		"total_fee":      fmt.Sprintf("%.2f", plan.PriceAmount),
		"title":          "SUB:" + plan.Title,
		"time":           strconv.FormatInt(common.GetTimestamp(), 10),
		"notify_url":     notifyUrl,
		"return_url":     returnUrl,
		"nonce_str":      common.GetRandomString(16),
	}

	hash := generateXunhupayHash(params, appSecret)
	params["hash"] = hash

	jsonData, err := common.Marshal(params)
	if err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒订阅 参数序列化失败 user_id=%d trade_no=%s error=%q", userId, tradeNo, err.Error()))
		common.ApiErrorMsg(c, "创建订单失败")
		return
	}

	resp, err := http.Post(gatewayUrl, "application/json", bytes.NewBuffer(jsonData))
	if err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒订阅 请求支付网关失败 user_id=%d trade_no=%s error=%q", userId, tradeNo, err.Error()))
		common.ApiErrorMsg(c, "请求支付网关失败")
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒订阅 读取响应失败 user_id=%d trade_no=%s error=%q", userId, tradeNo, err.Error()))
		common.ApiErrorMsg(c, "读取响应失败")
		return
	}

	var result map[string]interface{}
	if err := common.Unmarshal(body, &result); err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒订阅 解析响应失败 user_id=%d trade_no=%s error=%q body=%s", userId, tradeNo, err.Error(), string(body)))
		common.ApiErrorMsg(c, "解析响应失败")
		return
	}

	errcode, _ := result["errcode"].(float64)
	if errcode != 0 {
		errMsg, _ := result["errmsg"].(string)
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒订阅 支付网关返回错误 user_id=%d trade_no=%s errcode=%.0f errmsg=%s", userId, tradeNo, errcode, errMsg))
		common.ApiErrorMsg(c, fmt.Sprintf("支付网关错误: %s", errMsg))
		return
	}

	payUrl, ok := result["url"].(string)
	if !ok || payUrl == "" {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒订阅 支付网关未返回支付链接 user_id=%d trade_no=%s response=%s", userId, tradeNo, string(body)))
		common.ApiErrorMsg(c, "未获取到支付链接")
		return
	}

	order := &model.SubscriptionOrder{
		UserId:          userId,
		PlanId:          plan.Id,
		Money:           plan.PriceAmount,
		TradeNo:         tradeNo,
		PaymentMethod:   req.PaymentMethod,
		PaymentProvider: model.PaymentProviderXunhupay,
		CreateTime:      time.Now().Unix(),
		Status:          common.TopUpStatusPending,
	}
	if err := order.Insert(); err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒订阅 创建订单失败 user_id=%d trade_no=%s error=%q", userId, tradeNo, err.Error()))
		common.ApiErrorMsg(c, "创建订单失败")
		return
	}

	logger.LogInfo(c.Request.Context(), fmt.Sprintf("虎皮椒订阅 订单创建成功 user_id=%d plan_id=%d trade_no=%s money=%.2f payment_method=%s", userId, plan.Id, tradeNo, plan.PriceAmount, req.PaymentMethod))

	c.JSON(http.StatusOK, gin.H{"message": "success", "data": gin.H{"url": payUrl}})
}
