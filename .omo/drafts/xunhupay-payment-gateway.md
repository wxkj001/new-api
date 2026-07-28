# xunhupay-payment-gateway draft

status: awaiting-approval
intent: clear
review_required: false
classification: standard
pending_action: write .omo/plans/xunhupay-payment-gateway.md after explicit user approval

## Request

Add Xunhupay/Hupijiao payment gateway support using the official payment API documentation at https://www.xunhupay.com/doc/api/pay.html.

## Components Ledger

- C1 backend settings: add Xunhupay option keys/defaults and runtime setting variables so admins can configure appid, app secret, gateway URL, return URL, notify URL override, unit price, minimum topup, and enabled flag. Evidence: model/option.go initializes payment provider option keys around PayAddress/Stripe/Creem/Waffo; setting/payment_*.go stores provider settings.
- C2 backend topup creation: add amount calculation and payment request endpoint that creates a pending TopUp, signs the Xunhupay request, posts JSON to the gateway, validates signed JSON response, and returns a redirect/qrcode URL to the frontend. Evidence: controller/topup.go handles EPay creation; controller/topup_waffo.go handles dedicated provider flow.
- C3 backend webhook: add form POST callback handler that verifies hash, enforces status OD, checks provider/order/money, locks by trade_no, marks the order paid, credits quota once, logs topup, and returns literal success only after safe handling. Evidence: controller/topup.go EpayNotify and model/topup.go Recharge/RechageWaffo patterns.
- C4 provider registration/routes: expose /api/user/xunhupay/amount, /api/user/xunhupay/pay, and /api/xunhupay/webhook, and include enable_xunhupay_topup/min amount/pay method metadata in topup info. Evidence: router/api-router.go user payment routes and anonymous webhook routes; controller/payment_webhook_availability.go provider enablement gates.
- C5 frontend wallet flow: add Xunhupay payment type, response/request types, amount/payment API wrappers, dispatch handling, and redirect behavior. Evidence: web/src/features/wallet/constants.ts, api.ts, types.ts, lib/payment.ts, hooks/use-payment.ts.
- C6 admin UI/i18n/tests: add Xunhupay fields to payment settings validation/form, payment method dialog option/default icon, and all required frontend locale keys. Evidence: web/src/features/system-settings/integrations/payment-settings-section.tsx and payment-method-dialog.tsx; web/AGENTS.md requires i18n and typecheck/lint.

## Evidence

- Existing online payment enablement is compliance-gated. New Xunhupay enablement should follow controller/payment_webhook_availability.go rather than bypassing compliance.
- Existing non-Stripe payment methods currently flow through EPay, but Xunhupay docs define a different API contract: JSON POST to https://api.xunhupay.com/payment/do.html or backup https://api.dpweixin.com/payment/do.html, MD5 hash over sorted non-empty fields with APPSECRET appended, signed responses, and form POST notify callbacks returning literal success.
- Official docs confirm required request fields: version=1.1, appid, trade_order_id, total_fee, title, time, notify_url, nonce_str, hash; optional return_url/callback_url/plugins/attach. Payment creation returns errcode/errmsg/hash and either url/url_qrcode plus historically misnamed openid/order id.
- Official docs confirm notify callbacks are form POST, use status OD for paid, and require response body success; non-success triggers up to 6 retries. The plan must require idempotency and must verify callback total_fee against the local TopUp money before crediting quota.
- Official docs mention query/refund endpoints, but the original request references the required pay API. Query/refund/subscription support remains out of scope unless the user expands scope.
- TopUp already has PaymentProvider and PaymentMethod fields; adding distinct constants xunhupay and provider checks avoids treating a Xunhupay callback as an EPay callback.
- Backend JSON marshal/unmarshal must use common.Marshal/common.Unmarshal per AGENTS.md. MD5 hashing can use Go crypto/md5; response/request body JSON must not call encoding/json directly.
- Database changes are not required: TopUp already stores provider, method, money, trade_no, status, and timestamps.
- Frontend will need i18n because admin labels, validation, descriptions, and payment option copy are user-facing.
- Backend exploration confirmed setting/payment_*.go, model/option.go InitOptionMap/updateOptionMap, controller/payment_webhook_availability.go, controller/topup.go, model/topup.go, and router/api-router.go are the required backend surfaces. Frontend exploration confirmed wallet constants/api/types/lib/hooks plus system-settings payment UI and locale files are the required frontend surfaces.

## Adopted Decisions

- Add Xunhupay as a distinct provider, not as another EPay PayMethods entry. Reason: upstream endpoint, hash algorithm, callback fields, and response shape are separate.
- Use configurable gateway URL with default official URL. Reason: official docs explicitly recommend making the backup/platform URL configurable.
- Support one displayed Xunhupay wallet method by default named 虎皮椒, with method type xunhupay. Reason: official API does not ask the merchant to choose alipay/wxpay in the request; it returns url/url_qrcode.
- Implement only one-time topup recharge, not subscription purchase/refund/query. Reason: the user referenced the required payment API page, and existing subscription support only includes providers with subscription-specific implementation.
- Tests-after strategy with focused backend unit/handler tests and frontend unit tests. Reason: new provider integration touches multiple files but can be protected with deterministic signer, response handling, enablement, and dispatch tests without live network.

## Out Of Scope

- Live payment against real Xunhupay credentials.
- Subscription purchase through Xunhupay.
- Refund/query API integration unless later requested.
- Schema migration or database-specific SQL.
- Removing or changing protected project branding/metadata.

## Approval Brief

Plan approach: create one standard work plan for a dedicated Xunhupay/Hupijiao gateway across backend settings, topup request, signed webhook handling, frontend wallet dispatch, admin settings UI, i18n, and focused tests. The worker must preserve compliance gating, use common JSON helpers, keep callbacks idempotent with order locks/provider checks, and avoid live external calls in tests.

Approval needed: explicit approval to write .omo/plans/xunhupay-payment-gateway.md. Approval does not authorize implementation; a separate worker session must execute the plan.
