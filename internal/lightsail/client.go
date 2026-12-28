// Package lightsail 是 AWS 光帆客户端（SigV4 + JSON 1.1，无 SDK）。
//
// 手写 AWS Signature Version 4，直接对 Lightsail 的 JSON 1.1 端点做 POST。
// 不引入任何 aws-sdk-* 依赖。
//
// 能力边界：查实例、查流量、开机 / 停机、更换动态 IPv4。
// 不实现：定时开关机（光帆没有可靠的定时语义，且开关机会更换公网 IPv4）、
// 账户余额查询（光帆不提供）、抢占式保活（光帆没有抢占式实例）。
// 这些在 CapabilitiesFor 里按能力位返回 Unsupported。
//
// 计费口径：
//   - 额度是实例级套餐（bundleId 决定每月多少 TB），由 API 的
//     networking.monthlyTransfer.gbPerMonthAllocated 优先给出，bundle 表兜底；
//   - 用量取 NetworkIn 与 NetworkOut 两个指标，两者都计入额度；
//   - 统计窗口按 UTC 自然月；
//   - 内部换算到本项目统一的 GB 口径（GiB，1 GB = 1024^3 字节）。
package lightsail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/provider"
)

var (
	_ provider.Client            = (*Client)(nil)
	_ provider.PowerResultClient = (*Client)(nil)
)

const (
	service           = "lightsail"
	targetPrefix      = "Lightsail_20161128"
	requestTimeout    = 12 * time.Second
	maxAttempts       = 2
	dailyPeriodSecs   = 86_400
	hourlyPeriodSecs  = 3_600
	hourlyWindowHours = 24
)

var (
	defaultStopPollDelays = []time.Duration{
		100 * time.Millisecond, 1 * time.Second, 2 * time.Second, 3 * time.Second,
		5 * time.Second, 5 * time.Second, 5 * time.Second, 5 * time.Second, 5 * time.Second, 5 * time.Second,
	}
	// 单次启动轮询约 16.1s；停机轮询最坏 36.1s + 3 次启动轮询 (48.3s) + 退避 (5s+10s=15s) = 99.4s，
	// 给现有 120s 任务超时留出约 20s 请求余量。
	defaultStartPollDelays = []time.Duration{
		100 * time.Millisecond, 1 * time.Second, 2 * time.Second, 3 * time.Second,
		5 * time.Second, 5 * time.Second,
	}
	startRetryBackoffs = []time.Duration{5 * time.Second, 10 * time.Second}
)

// Client 一个 AWS 账号的调用客户端（Secret 已解密，仅存活于本次执行）。
type Client struct {
	httpClient      *http.Client
	sleep           func(context.Context, time.Duration) error
	pollDelays      []time.Duration
	startPollDelays []time.Duration
}

// NewClient 创建 Lightsail 客户端。
func NewClient() *Client {
	return &Client{httpClient: &http.Client{Timeout: requestTimeout}}
}

func (c *Client) sleepCtx(ctx context.Context, d time.Duration) error {
	if c.sleep != nil {
		return c.sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Client) stopPollDelays() []time.Duration {
	if len(c.pollDelays) > 0 {
		return c.pollDelays
	}
	return defaultStopPollDelays
}

func (c *Client) startPollDelaysSlice() []time.Duration {
	if len(c.startPollDelays) > 0 {
		return c.startPollDelays
	}
	if len(c.pollDelays) > 0 {
		return c.pollDelays
	}
	return defaultStartPollDelays
}

func (c *Client) ID() string { return domain.ProviderAWSLightsail }

type lightsailConfig struct {
	Region       string
	InstanceName string
}

func normalizeConfig(account domain.Account) lightsailConfig {
	return lightsailConfig{
		Region:       strings.ToLower(strings.TrimSpace(account.RegionID)),
		InstanceName: strings.TrimSpace(account.InstanceID),
	}
}

// 凭据拆分：account 以 AccessKeyID 承载 Access Key ID，secret 承载 Secret Access Key。
func splitCredentials(account domain.Account, secret string) (string, string) {
	return strings.TrimSpace(account.AccessKeyID), strings.TrimSpace(secret)
}

type apiError struct {
	Code    string
	Message string
	HTTP    int
}

func (e *apiError) Error() string {
	return fmt.Sprintf("AWS 接口错误 [%s] %s（HTTP %d）", e.Code, e.Message, e.HTTP)
}

func (e *apiError) retryable() bool {
	if e.HTTP == 429 || e.HTTP >= 500 {
		return true
	}
	lowerCode := strings.ToLower(e.Code)
	detail := lowerCode + " " + strings.ToLower(e.Message)
	if strings.Contains(lowerCode, "throttl") || strings.Contains(lowerCode, "unavailable") || strings.Contains(lowerCode, "internal") || strings.Contains(lowerCode, "timeout") || strings.Contains(lowerCode, "busy") {
		return true
	}
	if strings.Contains(detail, "timestamp") && (strings.Contains(detail, "expired") || strings.Contains(detail, "missing") || strings.Contains(detail, "notsupplied")) {
		return true
	}
	if lowerCode == "invalidsignatureexception" && (strings.Contains(detail, "expired") || strings.Contains(detail, "not yet current")) {
		return true
	}
	return false
}

func newAPIError(code, message string, status int) *apiError {
	return &apiError{Code: code, Message: message, HTTP: status}
}

// amzDate Unix 毫秒 → YYYYMMDDTHHMMSSZ。
func amzDate(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("20060102T150405Z")
}

func (c *Client) now() time.Time { return time.Now().UTC() }

// buildRequest 构造一个签好名的 POST 请求（纯函数部分可单测）。
func (c *Client) buildRequest(region, action, body, accessKeyID, secretAccessKey string, atMs int64) signedRequest {
	host := "lightsail." + region + ".amazonaws.com"
	target := targetPrefix + "." + action
	amz := amzDate(atMs)
	headers := [][2]string{
		{"content-type", "application/x-amz-json-1.1"},
		{"host", host},
		{"x-amz-date", amz},
		{"x-amz-target", target},
	}
	parts := signV4("POST", "/", "", headers, []byte(body), accessKeyID, secretAccessKey, region, service, amz)
	outHeaders := append([][2]string{}, headers...)
	outHeaders = append(outHeaders, [2]string{"authorization", parts.Authorization})
	return signedRequest{
		URL:     "https://" + host + "/",
		Headers: outHeaders,
		Body:    body,
	}
}

// call 发起一次签好名的 Lightsail JSON 1.1 调用。
//
// 只对读取动作（Get*）做退避重试；启停响应超时时，云端可能已经受理，
// 不重试以免重复下发。
func (c *Client) call(ctx context.Context, account domain.Account, secret, action, body string) (map[string]any, error) {
	accessKeyID, secretAccessKey := splitCredentials(account, secret)
	region := normalizeConfig(account).Region
	if region == "" {
		return nil, errors.New("缺少 AWS 区域配置")
	}
	if accessKeyID == "" || secretAccessKey == "" {
		return nil, errors.New("缺少 AWS 访问密钥")
	}

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		signed := c.buildRequest(region, action, body, accessKeyID, secretAccessKey, c.now().UnixMilli())
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, signed.URL, bytes.NewBufferString(signed.Body))
		if err != nil {
			return nil, fmt.Errorf("构造请求失败：%w", err)
		}
		for _, header := range signed.Headers {
			request.Header.Set(header[0], header[1])
		}
		response, err := c.httpClient.Do(request)
		if err != nil {
			lastErr = sanitizeError(fmt.Errorf("网络错误：%w", mapNetworkError(err)), accessKeyID, secretAccessKey)
		} else {
			bodyBytes, readErr := io.ReadAll(io.LimitReader(response.Body, 4<<20))
			_ = response.Body.Close()
			if readErr != nil {
				lastErr = sanitizeError(fmt.Errorf("读取响应失败：%w", readErr), accessKeyID, secretAccessKey)
			} else {
				value, parseErr := parseResponse(response.StatusCode, string(bodyBytes), action)
				if parseErr == nil {
					return value, nil
				}
				lastErr = sanitizeError(parseErr, accessKeyID, secretAccessKey)
			}
		}
		retryable := false
		if apiErr, ok := lastErr.(*apiError); ok {
			retryable = apiErr.retryable()

		} else if strings.Contains(lastErr.Error(), "网络错误") {
			// DNS 解析失败快速重试无意义，留给下一轮巡检。
			retryable = !strings.Contains(lastErr.Error(), "DNS 解析失败")
		}
		if !strings.HasPrefix(action, "Get") || !retryable || attempt+1 >= maxAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(250*(attempt+1)) * time.Millisecond):
		}
	}
	if lastErr == nil {
		lastErr = errors.New("未知调用失败")
	}
	return nil, lastErr
}

func mapNetworkError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return errors.New("请求超时")
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "dns") || strings.Contains(lower, "nxdomain") || strings.Contains(lower, "no such host"):
		return errors.New("DNS 解析失败")
	case strings.Contains(lower, "tls") || strings.Contains(lower, "certificate"):
		return errors.New("TLS 连接失败")
	default:
		return errors.New("网络连接失败")
	}
}

// parseResponse 解析 JSON 1.1 响应。错误体形如
// {"__type":"AccessDeniedException","message":"..."}，__type 可能带 com.amazonaws.lightsail# 前缀。
func parseResponse(status int, body, action string) (map[string]any, error) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		if status >= 200 && status < 300 {
			return map[string]any{}, nil
		}
		return nil, newAPIError(fmt.Sprintf("HTTP%d", status), action+" 返回空响应", status)
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(trimmed), &value); err != nil {
		return nil, fmt.Errorf("响应解析失败：%s 响应不是 JSON：%w", action, err)
	}
	errorType := ""
	if raw, ok := value["__type"].(string); ok && raw != "" {
		errorType = raw
	} else if raw, ok := value["code"].(string); ok && raw != "" {
		errorType = raw
	}
	if status < 200 || status >= 300 || errorType != "" {
		rawCode := errorType
		if rawCode == "" {
			rawCode = "UnknownError"
		}
		if idx := strings.LastIndex(rawCode, "#"); idx >= 0 {
			rawCode = rawCode[idx+1:]
		}
		message, _ := value["message"].(string)
		if message == "" {
			message, _ = value["Message"].(string)
		}
		if message == "" {
			message = "AWS 未返回错误说明"
		}
		return nil, newAPIError(rawCode, message, status)
	}
	return value, nil
}

// sanitizeError 上游错误可能回显签名与凭据，日志与界面不能直接信任。
func sanitizeError(err error, credentials ...string) error {
	clean := func(text string) string {
		lower := strings.ToLower(text)
		for _, key := range []string{"http://", "https://", "signature", "accesskey", "credential", "securitytoken"} {
			if strings.Contains(lower, key) {
				return "上游错误详情包含请求或凭据信息，已隐藏"
			}
		}
		for _, cred := range credentials {
			if cred != "" && strings.Contains(text, cred) {
				return "上游错误详情包含请求或凭据信息，已隐藏"
			}
		}
		flattened := strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(text)
		runes := []rune(flattened)
		if len(runes) > 300 {
			return string(runes[:300]) + "…"
		}
		return flattened
	}
	if apiErr, ok := err.(*apiError); ok {
		apiErr.Message = clean(apiErr.Message)
		if len(apiErr.Code) > 128 || !isSafeCode(apiErr.Code) {
			apiErr.Code = "unavailable"
		}
		return apiErr
	}
	return errors.New(clean(err.Error()))
}

func isSafeCode(code string) bool {
	for _, ch := range code {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '.' || ch == '_' || ch == '-') {
			return false
		}
	}
	return code != ""
}

// ---------------------------------------------------------------------------
// 实例
// ---------------------------------------------------------------------------

// GetInstanceDetails 查询配置的单个光帆实例（直接 GetInstance，不遍历区域）。
func (c *Client) GetInstanceDetails(ctx context.Context, account domain.Account, secret string) (domain.InstanceDetails, error) {
	config := normalizeConfig(account)
	if config.Region == "" || config.InstanceName == "" {
		return domain.InstanceDetails{}, errors.New("请填写 AWS 区域与实例名称")
	}
	body, _ := json.Marshal(map[string]any{"instanceName": config.InstanceName})
	value, err := c.call(ctx, account, secret, "GetInstance", string(body))
	if err != nil {
		return domain.InstanceDetails{}, err
	}
	item, ok := value["instance"].(map[string]any)
	if !ok {
		return domain.InstanceDetails{}, errors.New("GetInstance 响应缺少 instance 字段")
	}
	return parseInstance(item, config.Region), nil
}

// GetInstanceStatus 查询实例状态。
func (c *Client) GetInstanceStatus(ctx context.Context, account domain.Account, secret string) (string, error) {
	details, err := c.GetInstanceDetails(ctx, account, secret)
	if err != nil {
		return domain.StatusUnknown, err
	}
	return details.Status, nil
}

// parseInstance 解析 GetInstance 返回的实例对象。
func parseInstance(item map[string]any, fallbackRegion string) domain.InstanceDetails {
	state := nestedString(item, "state", "name")
	bundleID := strings.TrimSpace(nestedString(item, "bundleId"))
	quota := parseAllocatedQuotaGB(item)
	if quota == nil {
		region := nestedString(item, "location", "regionName")
		if region == "" {
			region = fallbackRegion
		}
		quota = bundleQuotaGBForRegion(bundleID, region)
	}
	ipv6 := ""
	if list, ok := item["ipv6Addresses"].([]any); ok && len(list) > 0 {
		if raw, ok := list[0].(string); ok {
			// Lightsail 的 IPv6 地址不带前缀长度，个别响应会带 /128
			ipv6 = strings.Split(raw, "/")[0]
		}
	}
	staticIP, _ := item["isStaticIp"].(bool)
	details := domain.InstanceDetails{
		Status:     parseStatus(state),
		PublicIP:   stringField(item, "publicIpAddress"),
		PublicIPv6: ipv6,
		StaticIP:   staticIP,
		BundleID:   bundleID,
		OSName:     stringField(item, "blueprintName"),
	}
	details.QuotaGB = quota
	return details
}

func stringField(item map[string]any, key string) string {
	value, _ := item[key].(string)
	return strings.TrimSpace(value)
}

func nestedString(item map[string]any, keys ...string) string {
	var current any = item
	for _, key := range keys {
		object, ok := current.(map[string]any)
		if !ok {
			return ""
		}
		current = object[key]
	}
	value, _ := current.(string)
	return value
}

// parseStatus 把 Lightsail 实例状态映射为本项目状态。
func parseStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running":
		return domain.StatusRunning
	case "stopped":
		return domain.StatusStopped
	case "starting":
		return domain.StatusStarting
	case "stopping":
		return domain.StatusStopping
	case "pending":
		return domain.StatusPending
	default:
		return domain.StatusUnknown
	}
}

// parseAllocatedQuotaGB 读取 networking.monthlyTransfer.gbPerMonthAllocated（GB，十进制）
// 并换算成本项目的 GB 口径（GiB）。
func parseAllocatedQuotaGB(item map[string]any) *float64 {
	raw := nestedValue(item, "networking", "monthlyTransfer", "gbPerMonthAllocated")
	if raw == nil {
		return nil
	}
	gb, ok := toFloat(raw)
	if !ok || gb <= 0 {
		return nil
	}
	// AWS 的 gbPerMonthAllocated 是十进制 GB（1 GB = 1e9 字节），先转字节再转 GiB。
	bytes := gb * 1_000_000_000
	return pointer(bytesToGiB(bytes))
}

func bundleQuotaGBForRegion(bundleID, region string) *float64 {
	gb := bundleMonthlyGBForRegion(bundleID, region)
	if gb == nil {
		return nil
	}
	// bundle 表为十进制 GB（1 TB = 1024 GB），转字节再转 GiB。
	bytes := *gb * 1_000_000_000
	return pointer(bytesToGiB(bytes))
}

func bytesToGiB(bytes float64) float64 {
	return bytes / (1024 * 1024 * 1024)
}

// toFloat 解析数字字段。字符串必须先整串是合法数字，否则
// fmt.Sscanf 会只吃掉前导数字并把 "2024-01-15T…" 当成 2024 秒。
func toFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, typed == typed
	case int64:
		return float64(typed), true
	case int:
		return float64(typed), true
	case json.Number:
		if parsed, err := typed.Float64(); err == nil && parsed == parsed {
			return parsed, true
		}
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0, false
		}
		if parsed, err := strconv.ParseFloat(text, 64); err == nil && parsed == parsed {
			return parsed, true
		}
	}
	return 0, false
}

func nestedValue(item map[string]any, keys ...string) any {
	var current any = item
	for _, key := range keys {
		object, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = object[key]
	}
	return current
}

func pointer[T any](value T) *T { return &value }

// ---------------------------------------------------------------------------
// 电源
// ---------------------------------------------------------------------------

// ControlInstance 开机 / 停机。光帆只有一个停机动作，shutdownMode 被忽略。
//
// StartInstance/StopInstance 必须返回 operations 数组；状态为 Pending 时
// 轮询 GetInstance 直到进入目标状态才算成功。响应缺 operations 或状态未知
// 一律视为解析失败，避免将未受理的意外响应误判为成功。
func (c *Client) ControlInstance(ctx context.Context, account domain.Account, secret, action, shutdownMode string) error {
	_, err := c.ControlInstanceWithDetails(ctx, account, secret, action, shutdownMode)
	return err
}

// ControlInstanceWithDetails 开机 / 停机并返回终态实例详情（含开机后新分配的动态 IPv4）。
func (c *Client) ControlInstanceWithDetails(ctx context.Context, account domain.Account, secret, action, _ string) (domain.InstanceDetails, error) {
	config := normalizeConfig(account)
	if config.Region == "" || config.InstanceName == "" {
		return domain.InstanceDetails{}, errors.New("请填写 AWS 区域与实例名称")
	}
	power := "start"
	fallbackStatus := domain.StatusRunning
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "stop":
		power = "stop"
		fallbackStatus = domain.StatusStopped
	case "start":
		power = "start"
	default:
		return domain.InstanceDetails{}, errors.New("action must be start or stop")
	}
	item, err := c.changePower(ctx, account, secret, config, power, false)
	if err != nil {
		return domain.InstanceDetails{}, err
	}
	// waitForInstanceState 返回的是 instance 对象；若操作同步完成未走轮询，补拉一次详情。
	if nestedString(item, "state", "name") != "" {
		return parseInstance(item, config.Region), nil
	}
	if details, detailErr := c.GetInstanceDetails(ctx, account, secret); detailErr == nil {
		return details, nil
	}
	return domain.InstanceDetails{Status: fallbackStatus}, nil
}

// operationState 读取 operations 数组的总体状态。
//
// 缺数组 / 空数组 / 未知状态都视为解析失败，避免掩盖未受理的指令。
func operationState(reply map[string]any, api string) (pending bool, err error) {
	operations, ok := reply["operations"].([]any)
	if !ok || len(operations) == 0 {
		return false, errors.New("响应解析失败：" + api + " 未返回操作结果")
	}
	pending = false
	for _, raw := range operations {
		op, ok := raw.(map[string]any)
		if !ok {
			return false, errors.New("响应解析失败：" + api + " 返回未知操作状态")
		}
		status, _ := op["status"].(string)
		switch status {
		case "Failed":
			return false, newAPIError("OperationFailed", api+" 执行失败", 200)
		case "Succeeded", "Completed":
			// isTerminal 显式为 false 时仍算进行中。
			if terminal, has := op["isTerminal"].(bool); has && !terminal {
				pending = true
			}
		case "NotStarted", "Started":
			pending = true
		default:
			return false, errors.New("响应解析失败：" + api + " 返回未知操作状态")
		}
	}
	return pending, nil
}

// changePower 下发开机 / 停机并在需要时轮询到终态。
//
// verifyIP 为真时（换 IP 流程）额外要求启动后的实例已拿到公网 IPv4。
func (c *Client) changePower(ctx context.Context, account domain.Account, secret string, config lightsailConfig, action string, verifyIP bool) (map[string]any, error) {
	api, expected := "StartInstance", "running"
	if action == "stop" {
		api, expected = "StopInstance", "stopped"
	}
	body, _ := json.Marshal(map[string]any{"instanceName": config.InstanceName})
	reply, err := c.call(ctx, account, secret, api, string(body))
	if err != nil {
		return nil, err
	}
	pending, err := operationState(reply, api)
	if err != nil {
		return nil, err
	}
	if !pending && !verifyIP {
		return reply, nil
	}
	return c.waitForInstanceState(ctx, account, secret, config, expected, verifyIP)
}

// ---------------------------------------------------------------------------
// 换 IP
// ---------------------------------------------------------------------------

// RotateIP 更换实例动态公网 IPv4（停机再启动触发 AWS 分配新动态 IPv4，IPv6 不变）。
func (c *Client) RotateIP(ctx context.Context, account domain.Account, secret string) (domain.RotatedIP, error) {
	config := normalizeConfig(account)
	if config.Region == "" || config.InstanceName == "" {
		return domain.RotatedIP{}, errors.New("请填写 AWS 区域与实例名称")
	}
	body, _ := json.Marshal(map[string]any{"instanceName": config.InstanceName})
	current, err := c.call(ctx, account, secret, "GetInstance", string(body))
	if err != nil {
		return domain.RotatedIP{}, err
	}
	item, _ := current["instance"].(map[string]any)
	oldIP, err := dynamicIPv4(item)
	if err != nil {
		return domain.RotatedIP{}, err
	}
	if _, err = c.changePower(ctx, account, secret, config, "stop", false); err != nil {
		return domain.RotatedIP{}, err
	}
	started, err := c.startWithRecovery(ctx, account, secret, config)
	if err != nil {
		return domain.RotatedIP{}, err
	}
	newIP := stringField(started, "publicIpAddress")
	if newIP == "" || newIP == oldIP {
		return domain.RotatedIP{}, errors.New("实例已重启，但公网 IPv4 未变化")
	}
	return domain.RotatedIP{OldIP: oldIP, NewIP: newIP}, nil
}

// startWithRecovery 在停机成功后有限重试启动（共 3 次尝试，间隔 5s/10s 退避）。
// 每次先通过 GetInstance 确认当前状态，避免对已在启动中或运行中的实例重复下发 StartInstance。
func (c *Client) startWithRecovery(ctx context.Context, account domain.Account, secret string, config lightsailConfig) (map[string]any, error) {
	body, _ := json.Marshal(map[string]any{"instanceName": config.InstanceName})
	maxStartAttempts := len(startRetryBackoffs) + 1
	var lastErr error
	for attempt := 0; attempt < maxStartAttempts; attempt++ {
		if attempt > 0 {
			if err := c.sleepCtx(ctx, startRetryBackoffs[attempt-1]); err != nil {
				lastErr = err
				break
			}
		}
		current, err := c.call(ctx, account, secret, "GetInstance", string(body))
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				break
			}
			continue
		}
		item, _ := current["instance"].(map[string]any)
		state := strings.ToLower(strings.TrimSpace(nestedString(item, "state", "name")))
		switch state {
		case "running":
			if stringField(item, "publicIpAddress") != "" {
				return item, nil
			}
			started, waitErr := c.waitForInstanceStateWithDelays(ctx, account, secret, config, "running", true, c.startPollDelaysSlice())
			if waitErr == nil {
				return started, nil
			}
			lastErr = waitErr
		case "pending", "starting":
			// 实例已在启动过程中：不再重复下发 StartInstance，仅继续轮询到 running + 公网 IP。
			started, waitErr := c.waitForInstanceStateWithDelays(ctx, account, secret, config, "running", true, c.startPollDelaysSlice())
			if waitErr == nil {
				return started, nil
			}
			lastErr = waitErr
		case "stopping":
			// 实例仍在停止中：不重复下发 StartInstance，也绝不触发 force stop。
			lastErr = errors.New("实例仍在停止中，暂未下发启动指令")
		case "stopped":
			reply, startErr := c.call(ctx, account, secret, "StartInstance", string(body))
			if startErr != nil {
				lastErr = startErr
				break
			}
			if _, opErr := operationState(reply, "StartInstance"); opErr != nil {
				lastErr = opErr
				break
			}
			started, waitErr := c.waitForInstanceStateWithDelays(ctx, account, secret, config, "running", true, c.startPollDelaysSlice())
			if waitErr == nil {
				return started, nil
			}
			lastErr = waitErr
		default:
			lastErr = fmt.Errorf("实例当前状态为 %q，无法确认是否可启动", state)
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, fmt.Errorf("换 IP 后启动实例失败，实例可能仍处于停止状态，请立即手动启动（%w）", lastErr)
}

// dynamicIPv4 校验实例是否为「运行中且有动态公网 IPv4」。
func dynamicIPv4(item map[string]any) (string, error) {
	state := nestedString(item, "state", "name")
	if state != "running" {
		return "", errors.New("仅运行中且有动态公网 IPv4 的实例可换 IP")
	}
	if isStatic, _ := item["isStaticIp"].(bool); isStatic {
		return "", errors.New("实例已绑定静态 IP，不支持通过停机重启更换公网 IP")
	}
	if addressType, _ := item["ipAddressType"].(string); addressType == "ipv6" {
		return "", errors.New("纯 IPv6 实例没有可更换的公网 IPv4")
	}
	ip := stringField(item, "publicIpAddress")
	if ip == "" {
		return "", errors.New("未检测到动态公网 IPv4")
	}
	if parsed := strings.Split(ip, "."); len(parsed) != 4 {
		return "", errors.New("未检测到动态公网 IPv4")
	}
	return ip, nil
}

// waitForInstanceState 轮询 GetInstance 直到进入目标状态（默认约 36 秒）。
func (c *Client) waitForInstanceState(ctx context.Context, account domain.Account, secret string, config lightsailConfig, expected string, requireIP bool) (map[string]any, error) {
	return c.waitForInstanceStateWithDelays(ctx, account, secret, config, expected, requireIP, c.stopPollDelays())
}

func (c *Client) waitForInstanceStateWithDelays(ctx context.Context, account domain.Account, secret string, config lightsailConfig, expected string, requireIP bool, delays []time.Duration) (map[string]any, error) {
	body, _ := json.Marshal(map[string]any{"instanceName": config.InstanceName})
	for _, delay := range delays {
		if err := c.sleepCtx(ctx, delay); err != nil {
			if expected == "stopped" {
				return nil, fmt.Errorf("实例停止轮询已中断，实例可能正在停止或已停止，请刷新并人工确认实例状态（未执行强制停机）：%w", err)
			}
			return nil, err
		}
		reply, err := c.call(ctx, account, secret, "GetInstance", string(body))
		if err != nil {
			return nil, err
		}
		item, _ := reply["instance"].(map[string]any)
		if nestedString(item, "state", "name") == expected {
			if !requireIP || stringField(item, "publicIpAddress") != "" {
				return item, nil
			}
		}
	}
	if expected == "stopped" {
		return nil, errors.New("实例停止轮询超时，实例可能正在停止或已停止，请刷新并人工确认实例状态（未执行强制停机）")
	}
	return nil, fmt.Errorf("实例尚未进入 %s 状态，请刷新检查实例状态", expected)
}

// ---------------------------------------------------------------------------
// 用量
// ---------------------------------------------------------------------------

type metricPoint struct {
	Timestamp int64
	Sum       float64
}

// GetUsage 读取本账期用量。月度流量按天粒度（period=86400）拉本月 UTC 1 日至今；
// opts.IncludeHourly 为真时额外并行拉近 24 小时（period=3600）回填小时图。
func (c *Client) GetUsage(ctx context.Context, account domain.Account, secret string, opts provider.UsageOptions) (domain.UsageReading, error) {
	config := normalizeConfig(account)
	if config.Region == "" || config.InstanceName == "" {
		return domain.UsageReading{}, errors.New("请填写 AWS 区域与实例名称")
	}
	now := c.now()
	nowSecs := now.Unix()
	monthStart := provider.BillingMonthStart(domain.ProviderAWSLightsail, now)
	start := monthStart.Unix()
	end := nowSecs
	if end <= start {
		return domain.UsageReading{At: now}, nil
	}

	type result struct {
		points []metricPoint
		err    error
	}
	fetch := func(metric string, period, from, to int64) result {
		points, err := c.metricSeries(ctx, account, secret, config.InstanceName, metric, period, from, to)
		return result{points: points, err: err}
	}

	var inDaily, outDaily result
	var inHourly, outHourly result
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); inDaily = fetch("NetworkIn", dailyPeriodSecs, start, end) }()
	go func() { defer wg.Done(); outDaily = fetch("NetworkOut", dailyPeriodSecs, start, end) }()
	wg.Wait()
	if inDaily.err != nil {
		return domain.UsageReading{}, inDaily.err
	}
	if outDaily.err != nil {
		return domain.UsageReading{}, outDaily.err
	}
	dailyPairs, err := pairDaily(inDaily.points, outDaily.points, start, end)
	if err != nil {
		return domain.UsageReading{}, err
	}
	// 月度按天累计历史点（从本月首个有数据的日期到当前）。
	var totalInBytes, totalOutBytes float64
	dailyPoints := make([]domain.TrafficPoint, 0, len(dailyPairs))
	for _, day := range dailyPairs {
		totalInBytes += day.inBytes
		totalOutBytes += day.outBytes
		dailyPoints = append(dailyPoints, domain.TrafficPoint{
			At:      time.Unix(day.daySec, 0).UTC(),
			Traffic: bytesToGiB(totalInBytes + totalOutBytes),
		})
	}

	reading := domain.UsageReading{
		UsedGB: bytesToGiB(totalInBytes + totalOutBytes),
		InGB:   bytesToGiB(totalInBytes),
		OutGB:  bytesToGiB(totalOutBytes),
		At:     now,
		Daily:  dailyPoints,
	}

	if opts.IncludeHourly {
		hourlyStart := hourlyWindowStart(nowSecs, start)
		if end > hourlyStart {
			// 小时回填属于展示增强：失败不阻断月度计量与熔断。
			var hourlyWG sync.WaitGroup
			hourlyWG.Add(2)
			go func() { defer hourlyWG.Done(); inHourly = fetch("NetworkIn", hourlyPeriodSecs, hourlyStart, end) }()
			go func() { defer hourlyWG.Done(); outHourly = fetch("NetworkOut", hourlyPeriodSecs, hourlyStart, end) }()
			hourlyWG.Wait()
			if inHourly.err == nil && outHourly.err == nil {
				if hours, hourlyErr := pairHourly(inHourly.points, outHourly.points, hourlyStart, end); hourlyErr == nil {
					reading.Hourly = buildHourlyCumulative(hours, bytesToGiB(totalInBytes+totalOutBytes), monthStart.Unix(), nowSecs)
				}
			}
		}
	}
	return reading, nil
}

// metricSeries 拉取一个指标在 [start, end) 的指定粒度序列。
func (c *Client) metricSeries(ctx context.Context, account domain.Account, secret, instanceName, metric string, periodSecs, start, end int64) ([]metricPoint, error) {
	body, _ := json.Marshal(map[string]any{
		"instanceName": instanceName,
		"metricName":   metric,
		"period":       periodSecs,
		"startTime":    start,
		"endTime":      end,
		"unit":         "Bytes",
		"statistics":   []string{"Sum"},
	})
	value, err := c.call(ctx, account, secret, "GetInstanceMetricData", string(body))
	if err != nil {
		return nil, err
	}
	if name, _ := value["metricName"].(string); name != metric {
		return nil, fmt.Errorf("响应解析失败：%s 返回的指标名不匹配", metric)
	}
	return parseMetricPoints(value)
}

func parseMetricPoints(value map[string]any) ([]metricPoint, error) {
	invalid := errors.New("响应解析失败：流量指标缺失或格式无效")
	items, ok := value["metricData"].([]any)
	if !ok {
		return nil, invalid
	}
	points := make([]metricPoint, 0, len(items))
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			return nil, invalid
		}
		timestamp, ok := parseTimestamp(item["timestamp"])
		if !ok {
			return nil, invalid
		}
		sum, ok := toFloat(item["sum"])
		if !ok || sum < 0 {
			return nil, invalid
		}
		if unit, has := item["unit"]; has {
			if unitString, _ := unit.(string); unitString != "" && unitString != "Bytes" {
				return nil, invalid
			}
		}
		points = append(points, metricPoint{Timestamp: timestamp, Sum: sum})
	}
	return points, nil
}

// parseTimestamp 时间戳既可能是 Unix 秒（数字）也可能是 ISO8601 字符串。
func parseTimestamp(value any) (int64, bool) {
	if number, ok := toFloat(value); ok {
		// 毫秒兼容（>1e12 视为毫秒）
		if number > 1e12 {
			return int64(number / 1000), true
		}
		return int64(number), true
	}
	text, ok := value.(string)
	if !ok {
		return 0, false
	}
	text = strings.TrimSpace(text)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05Z", time.RFC3339} {
		if parsed, err := time.Parse(layout, text); err == nil {
			return parsed.Unix(), true
		}
	}
	return 0, false
}

type dailyBucket struct {
	daySec            int64
	inBytes, outBytes float64
}

// pairDaily 按时间戳严格 1:1 匹配入 / 出向天桶，再按 UTC 日聚合。
func pairDaily(incoming, outgoing []metricPoint, start, end int64) ([]dailyBucket, error) {
	incomplete := errors.New("响应解析失败：进出流量指标不完整，保留上次数据")
	byTS := make(map[int64]float64, len(incoming))
	for _, point := range incoming {
		if point.Timestamp < start || point.Timestamp >= end {
			continue
		}
		if _, exists := byTS[point.Timestamp]; exists {
			return nil, incomplete
		}
		byTS[point.Timestamp] = point.Sum
	}
	days := map[int64]*dailyBucket{}
	order := []int64{}
	for _, point := range outgoing {
		if point.Timestamp < start || point.Timestamp >= end {
			continue
		}
		input, ok := byTS[point.Timestamp]
		if !ok {
			return nil, incomplete
		}
		delete(byTS, point.Timestamp)
		day := floorDiv(point.Timestamp, dailyPeriodSecs) * dailyPeriodSecs
		bucket, seen := days[day]
		if !seen {
			bucket = &dailyBucket{daySec: day}
			days[day] = bucket
			order = append(order, day)
		}
		bucket.inBytes += input
		bucket.outBytes += point.Sum
	}
	if len(byTS) > 0 {
		return nil, incomplete
	}
	slices.Sort(order)
	result := make([]dailyBucket, 0, len(order))
	for _, day := range order {
		result = append(result, *days[day])
	}
	return result, nil
}

type hourlyBucket struct {
	hourSec int64
	bytes   float64
}

// pairHourly 近 24 小时每小时桶配对（入 / 出向按时间戳严格 1:1 匹配）。
func pairHourly(incoming, outgoing []metricPoint, start, end int64) ([]hourlyBucket, error) {
	incomplete := errors.New("响应解析失败：小时流量指标不完整")
	byTS := make(map[int64]float64, len(incoming))
	for _, point := range incoming {
		if point.Timestamp < start || point.Timestamp >= end {
			continue
		}
		if _, exists := byTS[point.Timestamp]; exists {
			return nil, incomplete
		}
		byTS[point.Timestamp] = point.Sum
	}
	hours := map[int64]float64{}
	order := []int64{}
	for _, point := range outgoing {
		if point.Timestamp < start || point.Timestamp >= end {
			continue
		}
		input, ok := byTS[point.Timestamp]
		if !ok {
			return nil, incomplete
		}
		delete(byTS, point.Timestamp)
		hour := floorDiv(point.Timestamp, hourlyPeriodSecs) * hourlyPeriodSecs
		if _, seen := hours[hour]; !seen {
			order = append(order, hour)
		}
		hours[hour] += input + point.Sum
	}
	if len(byTS) > 0 {
		return nil, incomplete
	}
	slices.Sort(order)
	result := make([]hourlyBucket, 0, len(order))
	for _, hour := range order {
		result = append(result, hourlyBucket{hourSec: hour, bytes: hours[hour]})
	}
	return result, nil
}

// buildHourlyCumulative 由近 24 小时小时桶与当前月累计总量，倒推出每个整点的当月累计值。
//
// periodStartSec 是账期起点（月初零点，UTC）。提前于账期起点的小时桶直接丢弃，
// 不得被当成账期内的用量，否则累计值会倒扣出负数或跨月错位。
func buildHourlyCumulative(buckets []hourlyBucket, totalGB float64, periodStartSec, nowSecs int64) []domain.TrafficPoint {
	const hour = 3600
	currentHour := floorDiv(nowSecs, hour) * hour
	if currentHour < periodStartSec {
		return nil
	}
	windowStart := currentHour - hourlyWindowHours*hour
	if windowStart < periodStartSec {
		windowStart = periodStartSec
	}
	byHour := make(map[int64]float64, len(buckets))
	earliest := currentHour
	for _, bucket := range buckets {
		if bucket.hourSec < windowStart || bucket.hourSec > currentHour {
			continue
		}
		byHour[bucket.hourSec] += bucket.bytes
		if bucket.hourSec < earliest {
			earliest = bucket.hourSec
		}
	}
	points := make([]domain.TrafficPoint, 0, 25)
	running := totalGB
	ts := currentHour
	for {
		points = append(points, domain.TrafficPoint{At: time.Unix(ts, 0).UTC(), Traffic: running})
		if ts <= earliest {
			break
		}
		running -= bytesToGiB(byHour[ts])
		if running < 0 {
			running = 0
		}
		ts -= hour
	}
	// 反转成正序
	for i, j := 0, len(points)-1; i < j; i, j = i+1, j-1 {
		points[i], points[j] = points[j], points[i]
	}
	return points
}

// hourlyWindowStart 计算近 24 小时小时图的拉取起点（对齐 UTC 整点，不早于当前账期首日）。
func hourlyWindowStart(nowSecs, periodStartSecs int64) int64 {
	currentHour := floorDiv(nowSecs, hourlyPeriodSecs) * hourlyPeriodSecs
	start := currentHour - hourlyWindowHours*hourlyPeriodSecs
	if start < periodStartSecs {
		return periodStartSecs
	}
	return start
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// ---------------------------------------------------------------------------
// 能力闸门：光帆不提供余额与账单
// ---------------------------------------------------------------------------

// GetAccountBalance 光帆不支持账户余额查询（能力位为假），必须在发请求前返回 Unsupported。
func (c *Client) GetAccountBalance(context.Context, domain.Account, string) (domain.BillingBalance, error) {
	return domain.BillingBalance{}, provider.ErrUnsupported
}

// GetInstanceBill 光帆不支持实例账单查询（能力位为假），必须在发请求前返回 Unsupported。
func (c *Client) GetInstanceBill(context.Context, domain.Account, string, string) (domain.BillingBill, error) {
	return domain.BillingBill{}, provider.ErrUnsupported
}
