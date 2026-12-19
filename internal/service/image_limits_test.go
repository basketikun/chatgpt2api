package service

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
)

func TestClassifyAssistantNoImageText(t *testing.T) {
	// 2026-12-16 15:44:00 +08:00
	now := time.Date(2026, 12, 16, 15, 44, 0, 0, repository.ShanghaiZone)

	t.Run("policy refusal vetoes bare temporary phrase", func(t *testing.T) {
		d := ClassifyAssistantNoImageText("抱歉，我暂时无法创建图像，因为该请求违反了我们的内容政策。", now)
		if d.Kind != AssistantTextContentPolicy {
			t.Fatalf("got kind=%v, want ContentPolicy", d.Kind)
		}
	})

	t.Run("real production plan quota message with 17:11", func(t *testing.T) {
		d := ClassifyAssistantNoImageText("你的套餐目前额度不足，暂时无法创建图像，不过 17:11 后 会有更多额度可用。想试试其他内容吗？", now)
		if d.Kind != AssistantTextImageQuota {
			t.Fatalf("got kind=%v, want ImageQuota", d.Kind)
		}
		want := time.Date(2026, 12, 16, 17, 12, 0, 0, repository.ShanghaiZone).Unix()
		if d.CooldownUntil != want {
			t.Fatalf("CooldownUntil=%s, want %s", time.Unix(d.CooldownUntil, 0).In(repository.ShanghaiZone), time.Unix(want, 0).In(repository.ShanghaiZone))
		}
	})

	t.Run("chinese afternoon prefix and full-width colon", func(t *testing.T) {
		d := ClassifyAssistantNoImageText("你的套餐目前额度不足，不过 **下午 5：11** 后会有更多额度可用。", now)
		if d.Kind != AssistantTextImageQuota {
			t.Fatalf("got kind=%v, want ImageQuota", d.Kind)
		}
		want := time.Date(2026, 12, 16, 17, 12, 0, 0, repository.ShanghaiZone).Unix()
		if d.CooldownUntil != want {
			t.Fatalf("got %s, want %s", time.Unix(d.CooldownUntil, 0).In(repository.ShanghaiZone), time.Unix(want, 0).In(repository.ShanghaiZone))
		}
	})

	t.Run("midnight rollover for tomorrow clock time", func(t *testing.T) {
		late := time.Date(2026, 12, 16, 23, 30, 0, 0, repository.ShanghaiZone)
		d := ClassifyAssistantNoImageText("你的套餐目前额度不足，不过 00:15 后会有更多额度可用。", late)
		if d.Kind != AssistantTextImageQuota {
			t.Fatalf("got kind=%v, want ImageQuota", d.Kind)
		}
		want := time.Date(2026, 12, 17, 0, 16, 0, 0, repository.ShanghaiZone).Unix()
		if d.CooldownUntil != want {
			t.Fatalf("got %s, want %s", time.Unix(d.CooldownUntil, 0).In(repository.ShanghaiZone), time.Unix(want, 0).In(repository.ShanghaiZone))
		}
	})

	t.Run("english 12:15 AM and 5:11 PM", func(t *testing.T) {
		d1 := ClassifyAssistantNoImageText("You've hit the plus plan limit for image generation. More will be available after 5:11 PM.", now)
		want1 := time.Date(2026, 12, 16, 17, 12, 0, 0, repository.ShanghaiZone).Unix()
		if d1.Kind != AssistantTextImageQuota || d1.CooldownUntil != want1 {
			t.Fatalf("PM parse failed: %+v", d1)
		}
		late := time.Date(2026, 12, 16, 23, 30, 0, 0, repository.ShanghaiZone)
		d2 := ClassifyAssistantNoImageText("You've hit the plus plan limit for image generation. More will be available after 12:15 AM.", late)
		want2 := time.Date(2026, 12, 17, 0, 16, 0, 0, repository.ShanghaiZone).Unix()
		if d2.Kind != AssistantTextImageQuota || d2.CooldownUntil != want2 {
			t.Fatalf("12:15 AM parse failed: got %s, want %s", time.Unix(d2.CooldownUntil, 0).In(repository.ShanghaiZone), time.Unix(want2, 0).In(repository.ShanghaiZone))
		}
	})

	t.Run("real production short rate limit with markdown bold", func(t *testing.T) {
		d := ClassifyAssistantNoImageText("目前暂时无法生成图片，图片生成服务触发了频率限制，需要等待约 **3 分钟**后才能继续。", now)
		if d.Kind != AssistantTextImageRateLimit {
			t.Fatalf("got kind=%v, want ImageRateLimit", d.Kind)
		}
		want := now.Add(3*time.Minute + 30*time.Second).Unix()
		if d.CooldownUntil != want {
			t.Fatalf("got %d, want %d", d.CooldownUntil, want)
		}
	})

	t.Run("technical error", func(t *testing.T) {
		d := ClassifyAssistantNoImageText("抱歉，本次图片生成遇到技术错误，未能成功输出 800×800 商品图。请重新发送生成请求。", now)
		if d.Kind != AssistantTextTechnicalError {
			t.Fatalf("got kind=%v, want TechnicalError", d.Kind)
		}
	})

	t.Run("unknown conversational text stays unknown for polling", func(t *testing.T) {
		d := ClassifyAssistantNoImageText("好的，我来为您绘制这张商品图，请稍候。", now)
		if d.Kind != AssistantTextUnknown {
			t.Fatalf("got kind=%v, want Unknown", d.Kind)
		}
	})
}

func TestClassifyUpstreamLimitError(t *testing.T) {
	now := time.Date(2026, 12, 16, 9, 39, 0, 0, time.UTC)

	t.Run("real production /backend-api/files 429", func(t *testing.T) {
		err := &chatgpt.UpstreamHTTPError{
			Context:    "/backend-api/files",
			StatusCode: http.StatusTooManyRequests,
			Body:       `{"detail":{"code":"throttled","error_code":"throttled","message":"你已达到文件上传上限。请34分钟 内重试。","type":"throttled","reason":"upload_protection_limit_exceeded"}}`,
		}
		d := ClassifyUpstreamLimitError(err, now)
		if !d.Matched || d.OutcomeKind != repository.ImageOutcomeUploadCooldown || !d.Retryable || d.HTTPStatus != 429 {
			t.Fatalf("unexpected decision: %+v", d)
		}
		want := now.Add(34*time.Minute + 30*time.Second).Unix()
		if d.CooldownUntil != want {
			t.Fatalf("got %d, want %d", d.CooldownUntil, want)
		}
	})

	t.Run("codex stream rate_limit_exceeded with resets_at", func(t *testing.T) {
		resetAt := now.Add(12 * time.Minute).Unix()
		err := &chatgpt.CodexStreamError{Code: "rate_limit_exceeded", Message: "too many requests", ResetsAt: resetAt}
		d := ClassifyUpstreamLimitError(err, now)
		if !d.Matched || d.OutcomeKind != repository.ImageOutcomeImageCooldown || !d.Retryable {
			t.Fatalf("unexpected codex decision: %+v", d)
		}
		if d.CooldownUntil != resetAt+30 {
			t.Fatalf("got %d, want %d", d.CooldownUntil, resetAt+30)
		}
	})

	t.Run("web SSE inline rate limit error", func(t *testing.T) {
		err := errors.New("ChatGPT SSE upstream error: conversation_id=c1, events=map[], upstream_error=rate_limit_reached")
		d := ClassifyUpstreamLimitError(err, now)
		if !d.Matched || d.OutcomeKind != repository.ImageOutcomeImageCooldown || !d.Retryable {
			t.Fatalf("unexpected SSE decision: %+v", d)
		}
	})
}
