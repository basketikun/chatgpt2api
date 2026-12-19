package service

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

// 没有任何可用账号时应该立即返回 429 insufficient_quota，而不是每秒轮询直到客户端超时。
func TestImageLeaseFailsFastWithoutAccounts(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	accounts := NewAccountService(repo, NewProxyService(&config.Config{}))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	started := time.Now()
	_, err = accounts.AcquireImageLease(ctx, []string{"web"}, nil, true, nil)
	if err == nil {
		t.Fatal("expected error without accounts")
	}
	var ie *ImageError
	if !errors.As(err, &ie) || ie.Status != 429 || ie.Code != "insufficient_quota" {
		t.Fatalf("expected 429 insufficient_quota, got %T %v", err, err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("AcquireImageLease waited %s without accounts", elapsed)
	}
}

// 验证普通密钥严格隔离未授权套餐并清晰区分「无匹配授权账号」与「匹配账号冷却中」。
func TestImageLeaseDistinguishesUnauthorizedPlanFromCooldown(t *testing.T) {
	ctx := context.Background()
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "plan_isolation.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	cfg := &config.Config{
		ImageModelName: "gpt-image-2.6",
		Image:          config.ImageSettings{AccountConcurrency: 2, AccountRetries: 1},
	}
	proxy := NewProxyService(cfg)
	accounts := NewAccountService(repo, proxy)
	logs := NewLogService(repo)
	auth := NewAuthService(repo, "admin-key")
	ai := NewAIService(accounts, NewCatalogService(accounts, proxy, cfg), NewImageService(repo, cfg), logs, proxy, cfg)

	// 号池仅有一个正常的 self_serve_business_prolite 账号（非 Codex）
	email := "biz@example.test"
	tok := makeJWT(email, "self_serve_business_prolite", "client-test", time.Now().Add(48*time.Hour))
	if _, _, err := repo.SaveAccounts(ctx, []repository.Account{{
		AccessToken: tok,
		Email:       &email,
		AccountID:   "acct-biz",
		Type:        "self_serve_business_prolite",
		IsCodex:     false,
		Status:      "正常",
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}}); err != nil {
		t.Fatal(err)
	}

	// 普通密钥勾选原 4 项（free/plus/team/pro），未授权 self_serve_business_prolite
	keyItem, err := auth.Create(ctx, "Regular User", "user-4plan-key", []string{"free", "plus", "team", "pro"}, []string{"web", "codex"})
	if err != nil {
		t.Fatalf("Create key failed: %v", err)
	}
	ident, err := auth.Authenticate(ctx, "Bearer user-4plan-key", false)
	if err != nil {
		t.Fatalf("Authenticate failed: %v", err)
	}

	// 1. 严格隔离：未授权时立即失败，报 403 no_authorized_image_account 且记录明确事件日志
	callLog := logs.NewCallLog(ident, "/v1/images/generations", "gpt-image-2.6", "文生图", "a cat", time.Now())
	_, err = ai.Images(ctx, ImageRequest{Prompt: "a cat", Model: "gpt-image-2.6", Count: 1}, callLog)
	if err == nil {
		t.Fatal("expected error when key is not authorized for self_serve_business_prolite")
	}
	var ie *ImageError
	if !errors.As(err, &ie) {
		t.Fatalf("expected *ImageError, got %T: %v", err, err)
	}
	if ie.Status != http.StatusForbidden || ie.Code != "no_authorized_image_account" || ie.RetryAfter != 0 {
		t.Fatalf("unexpected error: status=%d code=%q retryAfter=%d msg=%q", ie.Status, ie.Code, ie.RetryAfter, ie.Error())
	}
	if !strings.Contains(ie.Error(), "authorized plans/routes") {
		t.Fatalf("error message should explain plan/route authorization mismatch: %q", ie.Error())
	}

	// 核查 callLog 持久化事件包含「无符合该密钥授权套餐/线路的可用账号」
	savedLogs, _, err := repo.Logs(ctx, "", "", 1, 10)
	if err != nil || len(savedLogs) == 0 {
		t.Fatalf("expected saved call log: len=%d err=%v", len(savedLogs), err)
	}
	rawEvents, _ := savedLogs[0].Detail["events"].([]any)
	foundMismatchEvent := false
	for _, raw := range rawEvents {
		ev, _ := raw.(map[string]any)
		if msg, _ := ev["message"].(string); msg == "无符合该密钥授权套餐/线路的可用账号" {
			foundMismatchEvent = true
			break
		}
	}
	if !foundMismatchEvent {
		t.Fatalf("expected authorization mismatch event in callLog, got events=%#v", rawEvents)
	}

	// 2. 线路不匹配（仅 codex 线路，但号池仅 web 账号）同样识别为授权不匹配
	_, err = accounts.AcquireImageLease(ctx, []string{"codex"}, []string{"self_serve_business_prolite"}, false, nil)
	if !errors.As(err, &ie) || ie.Status != http.StatusForbidden || ie.Code != "no_authorized_image_account" {
		t.Fatalf("route mismatch should return 403 no_authorized_image_account, got %v", err)
	}

	// 3. 授权 self_serve_business_prolite 后可正常选号获取租约
	if _, err := auth.Update(ctx, keyItem.ID, nil, nil, nil, []string{"free", "plus", "team", "pro", "self_serve_business_prolite"}, nil); err != nil {
		t.Fatalf("Update key failed: %v", err)
	}
	identAuth, err := auth.Authenticate(ctx, "Bearer user-4plan-key", false)
	if err != nil {
		t.Fatalf("Authenticate after update failed: %v", err)
	}
	lease, err := accounts.AcquireImageLease(ctx, identAuth.Routes, identAuth.Plans, false, nil)
	if err != nil {
		t.Fatalf("expected authorized key to acquire self_serve_business_prolite lease, got %v", err)
	}
	if lease.Email != email || lease.Type != "self_serve_business_prolite" {
		t.Fatalf("unexpected lease: %+v", lease)
	}

	// 4. 匹配账号进入冷却后，仍返回 429 insufficient_quota 与 Retry-After
	until := time.Now().UTC().Add(15 * time.Minute).Unix()
	accounts.FinishImageLease(ctx, lease, repository.ImageOutcome{
		Kind:          repository.ImageOutcomeImageCooldown,
		CooldownUntil: until,
		Reason:        "生图限流",
	})
	_, err = accounts.AcquireImageLease(ctx, identAuth.Routes, identAuth.Plans, false, nil)
	if !errors.As(err, &ie) {
		t.Fatalf("expected *ImageError when cooling, got %T %v", err, err)
	}
	if ie.Status != http.StatusTooManyRequests || ie.Code != "insufficient_quota" || ie.RetryAfter <= 0 {
		t.Fatalf("expected 429 insufficient_quota with RetryAfter > 0, got status=%d code=%q retryAfter=%d msg=%q", ie.Status, ie.Code, ie.RetryAfter, ie.Error())
	}
	if !strings.Contains(ie.Error(), "no available image quota") {
		t.Fatalf("unexpected cooldown message: %q", ie.Error())
	}
}

// 验证文本选号同样支持 self_serve_business_prolite 且严格遵循授权隔离。
func TestTextTokenForModelSupportsBusinessProlite(t *testing.T) {
	ctx := context.Background()
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "text_plan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	accounts := NewAccountService(repo, NewProxyService(&config.Config{}))
	email := "biz-text@example.test"
	tok := makeJWT(email, "self_serve_business_prolite", "client-test", time.Now().Add(48*time.Hour))
	if _, _, err := repo.SaveAccounts(ctx, []repository.Account{{
		AccessToken: tok,
		Email:       &email,
		Type:        "self_serve_business_prolite",
		Status:      "正常",
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}}); err != nil {
		t.Fatal(err)
	}

	if _, err := accounts.TextTokenForModel(ctx, nil, map[string]bool{"free": true, "plus": true, "team": true, "pro": true}, "auto"); err == nil {
		t.Fatal("expected text selection to isolate unauthorized self_serve_business_prolite account")
	}
	got, err := accounts.TextTokenForModel(ctx, nil, map[string]bool{"self_serve_business_prolite": true}, "auto")
	if err != nil || got != tok {
		t.Fatalf("expected authorized self_serve_business_prolite token, got=%q err=%v", got, err)
	}
}
