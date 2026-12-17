package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
)

type AssistantTextKind int

const (
	AssistantTextUnknown AssistantTextKind = iota
	AssistantTextContentPolicy
	AssistantTextImageQuota
	AssistantTextImageRateLimit
	AssistantTextTechnicalError
)

type AssistantTextDecision struct {
	Kind            AssistantTextKind
	CooldownUntil   int64
	DefaultBackoffs []time.Duration
	Reason          string
	RetryAfterSecs  int
}

type UpstreamLimitDecision struct {
	Matched         bool
	OutcomeKind     repository.ImageOutcomeKind
	CooldownUntil   int64
	DefaultBackoffs []time.Duration
	Reason          string
	HTTPStatus      int
	ErrorType       string
	ErrorCode       string
	Retryable       bool
	RetryAfterSecs  int
}

var (
	rePolicyRefusal = regexp.MustCompile(`(?i)(内容政策|安全政策|使用政策|安全规范|安全規範|内容规范|內容規範|内容安全|內容安全|违反.*政策|違反.*政策|不符合.*政策|不当内容|不當內容|版权|版權|未成年|content\s+policy|usage\s+polic|safety\s+(?:polic|guideline)|violat(?:es?|ing)\s+(?:our\s+)?(?:content|usage|safety)?\s*polic|copyright)`)

	rePlanQuotaRefusal = regexp.MustCompile(`(?i)(套餐.*?(?:额度|額度|配额|配額)不足|(?:额度|額度|配额|配額)不足.*?(?:图像|圖像|图片|圖片)|(?:会有|會有)更多(?:额度|額度|配额|配額)可用|(?:已)?(?:达到|達到).*?(?:图像|圖像|图片|圖片).*?(?:上限|限额|限額)|(?:图像|圖像|图片|圖片|生图|生圖)(?:生成)?(?:额度|額度|配额|配額)(?:已)?(?:用完|耗尽|耗盡|不足)|plan\s+limit.*image|limit\s+for\s+(?:creating|generating)\s+images|image\s+generation\s+limit|more\s+(?:images?\s+)?will\s+be\s+available\s+after|reached.*image.*(?:limit|cap)|out\s+of\s+image\s+(?:generation\s+)?(?:credits|quota))`)

	reRateLimitRefusal = regexp.MustCompile(`(?i)((?:频率|頻率)限制|(?:请求|請求)(?:过于|過於)(?:频繁|頻繁)|生成.*?(?:过于|過於)(?:频繁|頻繁)|(?:触发|觸發)了.*?(?:系统|系統)?(?:频率|頻率)?(?:限制|限流)|rate\s*limit|too\s+many\s+requests|generating\s+images\s+too\s+quickly|slow\s+down)`)

	reTechnicalRefusal = regexp.MustCompile(`(?i)(遇到技[术術][错錯誤]|技[术術]故障|生[图圖]服[务務].*?(?:异常|異常|故障)|technical\s+(?:error|issue))`)

	reUploadLimit = regexp.MustCompile(`(?i)(upload_protection_limit_exceeded|文件上传上限|文件上傳上限|file\s+upload\s+limit)`)

	// 中文相对时长：支持 "2小时30分钟"、"约 **3 分钟**"、"34分钟"、"45秒"
	reCNHourMin       = regexp.MustCompile(`(\d+)\s*\*{0,2}\s*(?:个)?(?:小时|小時)\s*(?:零|又)?\s*\*{0,2}\s*(\d+)\s*\*{0,2}\s*(?:分钟|分鐘|分)`)
	reCNDuration      = regexp.MustCompile(`(?:请|請|等待约?|等约?|约|約|需等待|需要等待约?)\s*\*{0,2}\s*(\d+)\s*\*{0,2}\s*(?:个)?(小时|小時|分钟|分鐘|秒)`)
	reCNDurationLoose = regexp.MustCompile(`\*{0,2}\s*(\d+)\s*\*{0,2}\s*(?:个)?(小时|小時|分钟|分鐘|秒)(?:\s*(?:内|內|后|後))`)

	// 英文相对时长
	reENHourMin  = regexp.MustCompile(`(?i)(\d+)\s*(?:hours?|hrs?)\s*(?:and\s*)?(\d+)\s*(?:minutes?|mins?)`)
	reENDuration = regexp.MustCompile(`(?i)(?:in|wait(?:\s+about)?|after|for)\s*\*{0,2}\s*(\d+)\s*\*{0,2}\s*(hours?|hrs?|minutes?|mins?|seconds?|secs?)\b`)

	// 精确时刻：支持 "不过 17:11 后"、"不过 **下午 5:11** 后"、"明天凌晨 0:15 后"、"after 5:11 PM"
	reClockTime = regexp.MustCompile(`(?i)(?:不过|不過|在|于|於|到|至|after|until|at)\s*\*{0,2}\s*(明天|次日|今天|今日)?\s*(凌晨|早上|上午|中午|下午|傍晚|晚上)?\s*\*{0,2}\s*(\d{1,2})\s*[:：]\s*(\d{2})\s*(AM|PM)?\s*\*{0,2}`)
)

var (
	quotaDefaultBackoffs  = []time.Duration{15 * time.Minute, 30 * time.Minute, 60 * time.Minute, 120 * time.Minute}
	rateDefaultBackoffs   = []time.Duration{3 * time.Minute, 6 * time.Minute, 15 * time.Minute, 30 * time.Minute}
	uploadDefaultBackoffs = []time.Duration{5 * time.Minute, 15 * time.Minute, 30 * time.Minute, 60 * time.Minute}
	http429Backoffs       = []time.Duration{3 * time.Minute, 10 * time.Minute, 30 * time.Minute, 60 * time.Minute}
)

// ClassifyAssistantNoImageText 对 Web 生图会话返回的无图助手文本做确定性分类。
// 优先级：1. 显式合规/安全拒图（前置否决防误锁全池） -> 2. 明确套餐额度耗尽 -> 3. 明确频率限制 -> 4. 明确技术故障 -> 5. 未知文本（放行进入轮询防重复生图）。
func ClassifyAssistantNoImageText(text string, now time.Time) AssistantTextDecision {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return AssistantTextDecision{Kind: AssistantTextUnknown}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// 1. 合规拒绝前置否决
	if rePolicyRefusal.MatchString(trimmed) {
		return AssistantTextDecision{Kind: AssistantTextContentPolicy, Reason: "内容政策拒绝"}
	}

	// 2. 套餐滚动额度耗尽
	if rePlanQuotaRefusal.MatchString(trimmed) {
		until, secs := parseCooldownTarget(trimmed, now, time.Minute, 24*time.Hour)
		reason := "生图套餐额度不足"
		if until > 0 {
			reason = fmt.Sprintf("生图额度不足（%s后恢复）", time.Unix(until, 0).In(repository.ShanghaiZone).Format("15:04"))
		}
		return AssistantTextDecision{
			Kind:            AssistantTextImageQuota,
			CooldownUntil:   until,
			DefaultBackoffs: quotaDefaultBackoffs,
			Reason:          reason,
			RetryAfterSecs:  secs,
		}
	}

	// 3. 短窗生图频率限制
	if reRateLimitRefusal.MatchString(trimmed) {
		until, secs := parseCooldownTarget(trimmed, now, 30*time.Second, 2*time.Hour)
		reason := "生图频率限流"
		if until > 0 {
			reason = fmt.Sprintf("生图频率限流（%s后恢复）", time.Unix(until, 0).In(repository.ShanghaiZone).Format("15:04"))
		}
		return AssistantTextDecision{
			Kind:            AssistantTextImageRateLimit,
			CooldownUntil:   until,
			DefaultBackoffs: rateDefaultBackoffs,
			Reason:          reason,
			RetryAfterSecs:  secs,
		}
	}

	// 4. 明确技术故障
	if reTechnicalRefusal.MatchString(trimmed) {
		return AssistantTextDecision{Kind: AssistantTextTechnicalError, Reason: "上游生图技术故障"}
	}

	return AssistantTextDecision{Kind: AssistantTextUnknown}
}

// ClassifyUpstreamLimitError 识别上传 429、会话/准备 429、Codex SSE 限流及 Web SSE 限流错误。
func ClassifyUpstreamLimitError(err error, now time.Time) UpstreamLimitDecision {
	if err == nil {
		return UpstreamLimitDecision{}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// 1. Codex 流式结构化错误
	var codexErr *chatgpt.CodexStreamError
	if errors.As(err, &codexErr) {
		combined := strings.ToLower(codexErr.Code + " " + codexErr.Message)
		if rePolicyRefusal.MatchString(codexErr.Code + " " + codexErr.Message) {
			return UpstreamLimitDecision{
				Matched:    true,
				HTTPStatus: http.StatusBadRequest,
				ErrorType:  "invalid_request_error",
				ErrorCode:  "content_policy_violation",
				Retryable:  false,
			}
		}
		if strings.Contains(combined, "rate_limit") || strings.Contains(combined, "usage_cap") ||
			strings.Contains(combined, "insufficient_quota") || strings.Contains(combined, "too_many") ||
			strings.Contains(combined, "quota") || rePlanQuotaRefusal.MatchString(codexErr.Message) ||
			reRateLimitRefusal.MatchString(codexErr.Message) {
			until, secs := codexCooldownUntil(codexErr, now)
			reason := "Codex 生图限流"
			if until > 0 {
				reason = fmt.Sprintf("Codex 限流（%s后恢复）", time.Unix(until, 0).In(repository.ShanghaiZone).Format("15:04"))
			}
			return UpstreamLimitDecision{
				Matched:         true,
				OutcomeKind:     repository.ImageOutcomeImageCooldown,
				CooldownUntil:   until,
				DefaultBackoffs: http429Backoffs,
				Reason:          reason,
				HTTPStatus:      http.StatusTooManyRequests,
				ErrorType:       "rate_limit_error",
				ErrorCode:       "rate_limit_exceeded",
				Retryable:       true,
				RetryAfterSecs:  secs,
			}
		}
		return UpstreamLimitDecision{}
	}

	// 2. HTTP 429 错误（区分文件上传限流与生图限流）
	var httpErr *chatgpt.UpstreamHTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusTooManyRequests {
		isUpload := strings.HasPrefix(httpErr.Context, "/backend-api/files") ||
			httpErr.Context == "image upload" ||
			reUploadLimit.MatchString(httpErr.Body)
		if isUpload {
			until, secs := parseHTTP429Cooldown(httpErr, now, 30*time.Second, 6*time.Hour)
			reason := "文件上传限流"
			if until > 0 {
				reason = fmt.Sprintf("文件上传限流（%s后恢复）", time.Unix(until, 0).In(repository.ShanghaiZone).Format("15:04"))
			}
			return UpstreamLimitDecision{
				Matched:         true,
				OutcomeKind:     repository.ImageOutcomeUploadCooldown,
				CooldownUntil:   until,
				DefaultBackoffs: uploadDefaultBackoffs,
				Reason:          reason,
				HTTPStatus:      http.StatusTooManyRequests,
				ErrorType:       "insufficient_quota",
				ErrorCode:       "insufficient_quota",
				Retryable:       true,
				RetryAfterSecs:  secs,
			}
		}
		// 非取图阶段的通用 429 视为账号生图限流
		if !strings.HasPrefix(httpErr.Context, "/backend-api/conversations/") &&
			!strings.HasPrefix(httpErr.Context, "/backend-api/conversation/") &&
			!strings.HasPrefix(httpErr.Context, "/backend-api/files/download/") &&
			httpErr.Context != "image download" {
			until, secs := parseHTTP429Cooldown(httpErr, now, 30*time.Second, 24*time.Hour)
			reason := "上游 HTTP 429 限流"
			if until > 0 {
				reason = fmt.Sprintf("上游 429 限流（%s后恢复）", time.Unix(until, 0).In(repository.ShanghaiZone).Format("15:04"))
			}
			return UpstreamLimitDecision{
				Matched:         true,
				OutcomeKind:     repository.ImageOutcomeImageCooldown,
				CooldownUntil:   until,
				DefaultBackoffs: http429Backoffs,
				Reason:          reason,
				HTTPStatus:      http.StatusTooManyRequests,
				ErrorType:       "rate_limit_error",
				ErrorCode:       "rate_limit_exceeded",
				Retryable:       true,
				RetryAfterSecs:  secs,
			}
		}
	}

	// 3. Web SSE 内联 upstream_error 限流
	msg := err.Error()
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "chatgpt sse upstream error") &&
		(strings.Contains(lower, "rate_limit") || strings.Contains(lower, "usage_cap") ||
			strings.Contains(lower, "too_many") || strings.Contains(lower, "throttl") ||
			strings.Contains(lower, "quota") || strings.Contains(lower, "limit")) {
		until, secs := parseCooldownTarget(msg, now, 30*time.Second, 24*time.Hour)
		return UpstreamLimitDecision{
			Matched:         true,
			OutcomeKind:     repository.ImageOutcomeImageCooldown,
			CooldownUntil:   until,
			DefaultBackoffs: http429Backoffs,
			Reason:          "上游会话流限流",
			HTTPStatus:      http.StatusTooManyRequests,
			ErrorType:       "rate_limit_error",
			ErrorCode:       "rate_limit_exceeded",
			Retryable:       true,
			RetryAfterSecs:  secs,
		}
	}

	return UpstreamLimitDecision{}
}

func codexCooldownUntil(e *chatgpt.CodexStreamError, now time.Time) (int64, int) {
	nowUnix := now.Unix()
	if e.ResetsAt > nowUnix {
		d := clampDuration(time.Duration(e.ResetsAt-nowUnix)*time.Second+30*time.Second, 30*time.Second, 24*time.Hour)
		return nowUnix + int64(d.Seconds()), int(d.Seconds())
	}
	if e.ResetsInSeconds > 0 {
		d := clampDuration(time.Duration(e.ResetsInSeconds)*time.Second+30*time.Second, 30*time.Second, 24*time.Hour)
		return nowUnix + int64(d.Seconds()), int(d.Seconds())
	}
	return parseCooldownTarget(e.Message, now, 30*time.Second, 24*time.Hour)
}

func parseHTTP429Cooldown(httpErr *chatgpt.UpstreamHTTPError, now time.Time, minDur, maxDur time.Duration) (int64, int) {
	nowUnix := now.Unix()

	// 1. 尝试解析 JSON 结构化重置时间 / message
	var raw map[string]any
	if json.Unmarshal([]byte(httpErr.Body), &raw) == nil {
		if d, ok := extractStructuredReset(raw, now); ok {
			d = clampDuration(d, minDur, maxDur)
			return nowUnix + int64(d.Seconds()), int(d.Seconds())
		}
		if detail, ok := raw["detail"].(map[string]any); ok {
			if d, ok := extractStructuredReset(detail, now); ok {
				d = clampDuration(d, minDur, maxDur)
				return nowUnix + int64(d.Seconds()), int(d.Seconds())
			}
			if msg, ok := detail["message"].(string); ok && msg != "" {
				if until, secs := parseCooldownTarget(msg, now, minDur, maxDur); until > 0 {
					return until, secs
				}
			}
		}
		if errObj, ok := raw["error"].(map[string]any); ok {
			if d, ok := extractStructuredReset(errObj, now); ok {
				d = clampDuration(d, minDur, maxDur)
				return nowUnix + int64(d.Seconds()), int(d.Seconds())
			}
			if msg, ok := errObj["message"].(string); ok && msg != "" {
				if until, secs := parseCooldownTarget(msg, now, minDur, maxDur); until > 0 {
					return until, secs
				}
			}
		}
	}

	// 2. 尝试解析 Retry-After 响应头
	if httpErr.RetryAfter != "" {
		if secs, err := strconv.Atoi(httpErr.RetryAfter); err == nil && secs > 0 {
			d := clampDuration(time.Duration(secs)*time.Second+30*time.Second, minDur, maxDur)
			return nowUnix + int64(d.Seconds()), int(d.Seconds())
		}
		if t, err := http.ParseTime(httpErr.RetryAfter); err == nil && t.After(now) {
			d := clampDuration(t.Sub(now)+30*time.Second, minDur, maxDur)
			return nowUnix + int64(d.Seconds()), int(d.Seconds())
		}
	}

	// 3. 兜底从原始 body 提取文本时长
	return parseCooldownTarget(httpErr.Body, now, minDur, maxDur)
}

func extractStructuredReset(obj map[string]any, now time.Time) (time.Duration, bool) {
	if obj == nil {
		return 0, false
	}
	for _, key := range []string{"resets_in_seconds", "clears_in", "retry_after", "retry_after_seconds"} {
		if v, ok := jsonFloat(obj[key]); ok && v > 0 {
			return time.Duration(v)*time.Second + 30*time.Second, true
		}
	}
	for _, key := range []string{"resets_at", "reset_after", "reset_at"} {
		switch val := obj[key].(type) {
		case float64:
			if int64(val) > now.Unix() {
				return time.Duration(int64(val)-now.Unix())*time.Second + 30*time.Second, true
			}
		case string:
			if t, err := time.Parse(time.RFC3339Nano, val); err == nil && t.After(now) {
				return t.Sub(now) + 30*time.Second, true
			}
		}
	}
	return 0, false
}

func jsonFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

// parseCooldownTarget 按优先级提取冷却目标时刻：先相对时长，再精确时刻；解析不到返回 0, 0（交由阶梯退避兜底）。
func parseCooldownTarget(text string, now time.Time, minDur, maxDur time.Duration) (int64, int) {
	if d, ok := parseRelativeDuration(text); ok {
		d = clampDuration(d, minDur, maxDur)
		return now.Unix() + int64(d.Seconds()), int(d.Seconds())
	}
	if d, ok := parseClockDuration(text, now); ok {
		d = clampDuration(d, minDur, maxDur)
		return now.Unix() + int64(d.Seconds()), int(d.Seconds())
	}
	return 0, 0
}

func parseRelativeDuration(text string) (time.Duration, bool) {
	if m := reCNHourMin.FindStringSubmatch(text); len(m) == 3 {
		h, _ := strconv.Atoi(m[1])
		minVal, _ := strconv.Atoi(m[2])
		if h > 0 || minVal > 0 {
			return time.Duration(h)*time.Hour + time.Duration(minVal)*time.Minute + 60*time.Second, true
		}
	}
	if m := reENHourMin.FindStringSubmatch(text); len(m) == 3 {
		h, _ := strconv.Atoi(m[1])
		minVal, _ := strconv.Atoi(m[2])
		if h > 0 || minVal > 0 {
			return time.Duration(h)*time.Hour + time.Duration(minVal)*time.Minute + 60*time.Second, true
		}
	}
	for _, re := range []*regexp.Regexp{reCNDuration, reCNDurationLoose} {
		if m := re.FindStringSubmatch(text); len(m) == 3 {
			n, _ := strconv.Atoi(m[1])
			if n <= 0 {
				continue
			}
			switch m[2] {
			case "小时", "小時":
				return time.Duration(n)*time.Hour + 60*time.Second, true
			case "分钟", "分鐘":
				return time.Duration(n)*time.Minute + 30*time.Second, true
			case "秒":
				return time.Duration(n)*time.Second + 15*time.Second, true
			}
		}
	}
	if m := reENDuration.FindStringSubmatch(text); len(m) == 3 {
		n, _ := strconv.Atoi(m[1])
		if n > 0 {
			unit := strings.ToLower(m[2])
			switch {
			case strings.HasPrefix(unit, "h"):
				return time.Duration(n)*time.Hour + 60*time.Second, true
			case strings.HasPrefix(unit, "m"):
				return time.Duration(n)*time.Minute + 30*time.Second, true
			case strings.HasPrefix(unit, "s"):
				return time.Duration(n)*time.Second + 15*time.Second, true
			}
		}
	}
	return 0, false
}

func parseClockDuration(text string, now time.Time) (time.Duration, bool) {
	m := reClockTime.FindStringSubmatch(text)
	if len(m) != 6 {
		return 0, false
	}
	dayHint := m[1]
	cnPeriod := m[2]
	hour, err1 := strconv.Atoi(m[3])
	minute, err2 := strconv.Atoi(m[4])
	ampm := strings.ToUpper(m[5])
	if err1 != nil || err2 != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, false
	}
	switch {
	case ampm == "AM":
		if hour == 12 {
			hour = 0
		}
	case ampm == "PM":
		if hour >= 1 && hour <= 11 {
			hour += 12
		}
	case cnPeriod == "下午" || cnPeriod == "傍晚" || cnPeriod == "晚上":
		if hour >= 1 && hour <= 11 {
			hour += 12
		}
	case cnPeriod == "凌晨":
		if hour == 12 {
			hour = 0
		}
	}
	localNow := now.In(repository.ShanghaiZone)
	target := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), hour, minute, 0, 0, repository.ShanghaiZone)
	if dayHint == "明天" || dayHint == "次日" {
		target = target.Add(24 * time.Hour)
	} else if target.Before(localNow.Add(-5 * time.Minute)) {
		target = target.Add(24 * time.Hour)
	} else if !target.After(localNow) {
		return 2 * time.Minute, true
	}
	return target.Sub(localNow) + 60*time.Second, true
}

func clampDuration(d, minDur, maxDur time.Duration) time.Duration {
	if d < minDur {
		return minDur
	}
	if d > maxDur {
		return maxDur
	}
	return d
}
