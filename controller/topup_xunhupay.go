package controller

import (
	"bytes"
	"crypto/md5"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
)

// XunhupayPayRequest is the request body for Xunhupay payment.
type XunhupayPayRequest struct {
	Amount        int64  `json:"amount"`
	PaymentMethod string `json:"payment_method"` // xunhupay_alipay or xunhupay_wxpay
}

// getXunhupayCredentials returns the AppID and AppSecret for the given payment method.
func getXunhupayCredentials(paymentMethod string) (appId string, appSecret string) {
	if paymentMethod == model.PaymentMethodXunhupayAlipay {
		return setting.XunhupayAlipayAppId, setting.XunhupayAlipayAppSecret
	}
	// Default to WeChat credentials
	return setting.XunhupayAppId, setting.XunhupayAppSecret
}

// RequestXunhupayAmount calculates the payment amount for a given top-up amount.
func RequestXunhupayAmount(c *gin.Context) {
	var req XunhupayPayRequest
	err := c.ShouldBindJSON(&req)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "参数错误"})
		return
	}
	if req.Amount < getMinTopup() {
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": fmt.Sprintf("充值数量不能小于 %d", getMinTopup())})
		return
	}

	id := c.GetInt("id")
	group, err := model.GetUserGroup(id, true)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "获取用户分组失败"})
		return
	}
	payMoney := getPayMoney(req.Amount, group)
	if payMoney < 0.01 {
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "充值金额过低"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "success", "data": strconv.FormatFloat(payMoney, 'f', 2, 64)})
}

// generateXunhupayHash generates an MD5 signature for the given parameters and app secret.
func generateXunhupayHash(params map[string]string, appSecret string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	raw := ""
	for _, k := range keys {
		v := params[k]
		if v == "" || k == "hash" {
			continue
		}
		if raw != "" {
			raw += "&"
		}
		raw += k + "=" + v
	}
	raw += appSecret
	return fmt.Sprintf("%x", md5.Sum([]byte(raw)))
}

// RequestXunhupayPay creates a payment order with Xunhupay and returns the redirect URL.
func RequestXunhupayPay(c *gin.Context) {
	var req XunhupayPayRequest
	err := c.ShouldBindJSON(&req)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "参数错误"})
		return
	}
	if req.Amount < getMinTopup() {
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": fmt.Sprintf("充值数量不能小于 %d", getMinTopup())})
		return
	}

	id := c.GetInt("id")
	group, err := model.GetUserGroup(id, true)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "获取用户分组失败"})
		return
	}
	payMoney := getPayMoney(req.Amount, group)
	if payMoney < 0.01 {
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "充值金额过低"})
		return
	}

	appId, appSecret := getXunhupayCredentials(req.PaymentMethod)
	if appId == "" || appSecret == "" {
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "该支付方式未配置"})
		return
	}

	gatewayUrl := setting.XunhupayApiAddress
	if gatewayUrl == "" {
		gatewayUrl = "https://api.xunhupay.com/payment/do.html"
	}

	notifyUrl := service.GetCallbackAddress() + "/api/xunhupay/webhook"
	if setting.XunhupayNotifyUrl != "" {
		notifyUrl = strings.TrimRight(setting.XunhupayNotifyUrl, "/") + "/api/xunhupay/webhook"
	}
	returnUrl := paymentReturnPath("/wallet?show_history=true")
	if setting.XunhupayReturnUrl != "" {
		returnUrl = strings.TrimRight(setting.XunhupayReturnUrl, "/") + "/wallet?show_history=true"
	}

	tradeNo := fmt.Sprintf("XH%d%s", id, fmt.Sprintf("%s%d", common.GetRandomString(6), time.Now().Unix()))

	params := map[string]string{
		"version":        "1.1",
		"appid":          appId,
		"trade_order_id": tradeNo,
		"total_fee":      fmt.Sprintf("%.2f", payMoney),
		"title":          "Recharge " + strconv.FormatInt(req.Amount, 10),
		"time":           strconv.FormatInt(common.GetTimestamp(), 10),
		"notify_url":     notifyUrl,
		"return_url":     returnUrl,
		"nonce_str":      common.GetRandomString(16),
	}

	hash := generateXunhupayHash(params, appSecret)
	params["hash"] = hash

	jsonData, err := common.Marshal(params)
	if err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒 参数序列化失败 user_id=%d trade_no=%s error=%q", id, tradeNo, err.Error()))
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "创建订单失败"})
		return
	}

	resp, err := http.Post(gatewayUrl, "application/json", bytes.NewBuffer(jsonData))
	if err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒 请求支付网关失败 user_id=%d trade_no=%s error=%q", id, tradeNo, err.Error()))
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "请求支付网关失败"})
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒 读取响应失败 user_id=%d trade_no=%s error=%q", id, tradeNo, err.Error()))
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "读取响应失败"})
		return
	}

	var result map[string]interface{}
	err = common.Unmarshal(body, &result)
	if err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒 解析响应失败 user_id=%d trade_no=%s error=%q body=%s", id, tradeNo, err.Error(), string(body)))
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "解析响应失败"})
		return
	}

	errcode, _ := result["errcode"].(float64)
	if errcode != 0 {
		errMsg, _ := result["errmsg"].(string)
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒 支付网关返回错误 user_id=%d trade_no=%s errcode=%.0f errmsg=%s", id, tradeNo, errcode, errMsg))
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": fmt.Sprintf("支付网关错误: %s", errMsg)})
		return
	}

	url, ok := result["url"].(string)
	if !ok || url == "" {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒 支付网关未返回支付链接 user_id=%d trade_no=%s response=%s", id, tradeNo, string(body)))
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "未获取到支付链接"})
		return
	}

	amount := req.Amount
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		dAmount := decimal.NewFromInt(amount)
		dQuotaPerUnit := decimal.NewFromFloat(common.QuotaPerUnit)
		amount = dAmount.Div(dQuotaPerUnit).IntPart()
	}

	// Determine the specific payment method for the order record
	paymentMethod := req.PaymentMethod
	if paymentMethod == "" {
		paymentMethod = model.PaymentMethodXunhupayWxpay
	}

	topUp := &model.TopUp{
		UserId:          id,
		Amount:          amount,
		Money:           payMoney,
		TradeNo:         tradeNo,
		PaymentMethod:   paymentMethod,
		PaymentProvider: model.PaymentProviderXunhupay,
		CreateTime:      time.Now().Unix(),
		Status:          common.TopUpStatusPending,
	}
	err = topUp.Insert()
	if err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒 创建充值订单失败 user_id=%d trade_no=%s amount=%d money=%.2f error=%q", id, tradeNo, amount, payMoney, err.Error()))
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "创建订单失败"})
		return
	}

	logger.LogInfo(c.Request.Context(), fmt.Sprintf("虎皮椒 充值订单创建成功 user_id=%d trade_no=%s amount=%d money=%.2f payment_method=%s url=%q", id, tradeNo, amount, payMoney, paymentMethod, url))

	c.JSON(http.StatusOK, gin.H{"message": "success", "data": gin.H{"url": url, "trade_no": tradeNo}})
}

// XunhupayWebhook handles the Xunhupay payment callback.
func XunhupayWebhook(c *gin.Context) {
	if !isXunhupayWebhookEnabled() {
		logger.LogWarn(c.Request.Context(), fmt.Sprintf("虎皮椒 webhook 被拒绝 reason=webhook_disabled path=%q client_ip=%s", c.Request.RequestURI, c.ClientIP()))
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}

	if err := c.Request.ParseForm(); err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒 webhook 表单解析失败 path=%q client_ip=%s error=%q", c.Request.RequestURI, c.ClientIP(), err.Error()))
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}

	params := map[string]string{
		"trade_order_id": c.Request.PostForm.Get("trade_order_id"),
		"total_fee":      c.Request.PostForm.Get("total_fee"),
		"transaction_id": c.Request.PostForm.Get("transaction_id"),
		"open_order_id":  c.Request.PostForm.Get("open_order_id"),
		"status":         c.Request.PostForm.Get("status"),
		"hash":           c.Request.PostForm.Get("hash"),
	}

	receivedHash := params["hash"]
	delete(params, "hash")

	// Try WeChat secret first, then Alipay secret for hash verification
	expectedHash := generateXunhupayHash(params, setting.XunhupayAppSecret)
	if expectedHash != receivedHash && setting.XunhupayAlipayAppSecret != "" {
		expectedHash = generateXunhupayHash(params, setting.XunhupayAlipayAppSecret)
	}
	if expectedHash != receivedHash {
		logger.LogWarn(c.Request.Context(), fmt.Sprintf("虎皮椒 webhook 验签失败 trade_order_id=%s client_ip=%s expected=%s received=%s", params["trade_order_id"], c.ClientIP(), expectedHash, receivedHash))
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}

	tradeOrderId := params["trade_order_id"]

	if params["status"] != "OD" {
		logger.LogInfo(c.Request.Context(), fmt.Sprintf("虎皮椒 webhook 忽略非支付事件 trade_order_id=%s status=%s client_ip=%s", tradeOrderId, params["status"], c.ClientIP()))
		_, _ = c.Writer.Write([]byte("success"))
		return
	}

	LockOrder(tradeOrderId)
	defer UnlockOrder(tradeOrderId)

	// Dispatch by trade_no prefix: subscription orders use "XHSUB" prefix
	if strings.HasPrefix(tradeOrderId, "XHSUB") {
		if err := model.CompleteSubscriptionOrder(tradeOrderId, common.GetJsonString(params), model.PaymentProviderXunhupay, ""); err != nil {
			logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒 订阅完成失败 trade_order_id=%s client_ip=%s error=%q", tradeOrderId, c.ClientIP(), err.Error()))
			_, _ = c.Writer.Write([]byte("fail"))
			return
		}
		logger.LogInfo(c.Request.Context(), fmt.Sprintf("虎皮椒 订阅完成 trade_order_id=%s client_ip=%s", tradeOrderId, c.ClientIP()))
		_, _ = c.Writer.Write([]byte("success"))
		return
	}

	err := model.RechargeXunhupay(tradeOrderId, c.ClientIP())
	if err != nil {
		logger.LogError(c.Request.Context(), fmt.Sprintf("虎皮椒 充值处理失败 trade_order_id=%s client_ip=%s error=%q", tradeOrderId, c.ClientIP(), err.Error()))
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}

	_, _ = c.Writer.Write([]byte("success"))
}
