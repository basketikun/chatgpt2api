package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	stdhttp "net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	http "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
)

type multiAccountWebStub struct {
	tls_client.HttpClient
	mu             sync.Mutex
	behaviorByTok  map[string]string // "ok" | "quota_text" | "upload_429" | "policy" | "delayed_text_then_img"
	pollCountByCID map[string]int
	callsByTok     map[string]int
	fixture        []byte
}

func (stub *multiAccountWebStub) Do(req *http.Request) (*http.Response, error) {
	tok := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	stub.mu.Lock()
	mode := stub.behaviorByTok[tok]
	if stub.callsByTok == nil {
		stub.callsByTok = map[string]int{}
	}
	if req.URL.Path == "/backend-api/f/conversation" || req.URL.Path == "/backend-api/files" {
		stub.callsByTok[tok]++
	}
	stub.mu.Unlock()

	pngBytes, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	if stub.fixture != nil {
		pngBytes = stub.fixture
	}

	switch req.URL.Path {
	case "/":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("<html></html>"))}, nil
	case "/backend-api/sentinel/chat-requirements/prepare", "/backend-api/f/conversation/prepare":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	case "/backend-api/sentinel/chat-requirements/finalize":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"token":"test-only"}`))}, nil
	case "/backend-api/files":
		if mode == "upload_429" {
			body := `{"detail":{"code":"throttled","error_code":"throttled","message":"你已达到文件上传上限。请34分钟 内重试。","type":"throttled","reason":"upload_protection_limit_exceeded"}}`
			return &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"file_id":"file-1","upload_url":"https://unit.invalid/upload-blob"}`))}, nil
	case "/upload-blob":
		return &http.Response{StatusCode: 201, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	case "/backend-api/files/file-1/uploaded":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"status":"success"}`))}, nil
	case "/backend-api/f/conversation":
		cid := "cid-" + mode
		switch mode {
		case "quota_text":
			sse := fmt.Sprintf("data: {\"conversation_id\":%q,\"message\":{\"id\":\"m1\",\"author\":{\"role\":\"assistant\"},\"content\":{\"parts\":[\"你的套餐目前额度不足，暂时无法创建图像，不过 17:11 后 会有更多额度可用。想试试其他内容吗？\"]}}}\n\ndata: [DONE]\n", cid)
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sse))}, nil
		case "policy":
			sse := fmt.Sprintf("data: {\"conversation_id\":%q,\"message\":{\"id\":\"m1\",\"author\":{\"role\":\"assistant\"},\"content\":{\"parts\":[\"抱歉，我暂时无法创建图像，因为该请求违反了我们的内容政策。\"]}}}\n\ndata: [DONE]\n", cid)
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sse))}, nil
		case "delayed_text_then_img":
			sse := fmt.Sprintf("data: {\"conversation_id\":%q,\"message\":{\"id\":\"m1\",\"author\":{\"role\":\"assistant\"},\"content\":{\"parts\":[\"好的，正在为您绘制商品图，请稍候。\"]}}}\n\ndata: [DONE]\n", cid)
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sse))}, nil
		default:
			sse := fmt.Sprintf("data: {\"conversation_id\":%q}\n\ndata: [DONE]\n", cid)
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sse))}, nil
		}
	case "/backend-api/conversations/cid-quota_text", "/backend-api/conversations/cid-policy":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"messages":[]}`))}, nil
	case "/backend-api/conversations/cid-delayed_text_then_img":
		stub.mu.Lock()
		if stub.pollCountByCID == nil {
			stub.pollCountByCID = map[string]int{}
		}
		stub.pollCountByCID["delayed"]++
		n := stub.pollCountByCID["delayed"]
		stub.mu.Unlock()
		if n == 1 {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"messages":[]}`))}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"messages":[{"author":{"role":"tool"},"content":{"parts":[{"content_type":"image_asset_pointer","metadata":{"generation":true},"asset_pointer":"file-service://mock-file"}]}}]}`))}, nil
	case "/backend-api/conversations/cid-ok", "/backend-api/conversations/cid-upload_429":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"messages":[{"author":{"role":"tool"},"content":{"parts":[{"content_type":"image_asset_pointer","metadata":{"generation":true},"asset_pointer":"file-service://mock-file"}]}}]}`))}, nil
	case "/backend-api/files/download/mock-file":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"download_url":"https://unit.invalid/fixture"}`))}, nil
	case "/fixture":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(pngBytes)))}, nil
	default:
		return nil, fmt.Errorf("unexpected test endpoint %s", req.URL.Path)
	}
}

func TestAIImageSanitizationErrorDoesNotSwitchAccounts(t *testing.T) {
	ctx := context.Background()
	accounts, ai, stub, tokens := setupMultiWebAI(t, map[string]string{"first@example.test": "ok", "second@example.test": "ok"})
	ai.config.Image.StripMetadata = true
	pngData := makeValidPNG(t, 1, 2, 3)
	stub.fixture = pngData[:len(pngData)-1]
	log := ai.logs.NewCallLog(Identity{ID: "admin", Routes: []string{"web"}}, "/v1/images/generations", "gpt-image-2.6", "POST", "test", time.Now())
	_, err := ai.Images(ctx, ImageRequest{Prompt: "test", Count: 1}, log)
	var imageErr *ImageError
	if !errors.As(err, &imageErr) || imageErr.Status != stdhttp.StatusBadGateway ||
		imageErr.Code != "image_sanitization_failed" || imageRetryable(imageErr) {
		t.Fatalf("unexpected sanitization failure: %v", err)
	}
	if len(stub.callsByTok) != 1 {
		t.Fatalf("generated using %d accounts, want 1", len(stub.callsByTok))
	}
	for _, token := range tokens {
		item, err := accounts.Account(ctx, token)
		if err != nil || item.Status != "正常" || item.ImageInflight != 0 {
			t.Fatalf("unexpected account state after sanitization failure: status=%q in-flight=%d err=%v",
				item.Status, item.ImageInflight, err)
		}
	}
	files, err := ai.images.localImages()
	if err != nil || len(files) != 0 {
		t.Fatalf("sanitization failure stored files: %d, %v", len(files), err)
	}
}

func setupMultiWebAI(t *testing.T, modes map[string]string) (*AccountService, *AIService, *multiAccountWebStub, map[string]string) {
	t.Helper()
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	cfg := &config.Config{
		DefaultModel:   "gpt-6-2",
		ImageModelName: "gpt-image-2.6",
		Image: config.ImageSettings{
			AccountConcurrency:     3,
			AccountRetries:         2,
			PollTimeoutSeconds:     2,
			PollIntervalSeconds:    0.05,
			PollInitialWaitSeconds: 0.01,
		},
	}
	proxy := NewProxyService(cfg)
	stub := &multiAccountWebStub{behaviorByTok: map[string]string{}}
	proxy.tlsClient["|300"] = stub
	accounts := NewAccountService(repo, proxy)
	tokByEmail := map[string]string{}
	// Deterministic order by email
	emails := make([]string, 0, len(modes))
	for em := range modes {
		emails = append(emails, em)
	}
	for i := 0; i < len(emails); i++ {
		for j := i + 1; j < len(emails); j++ {
			if emails[j] < emails[i] {
				emails[i], emails[j] = emails[j], emails[i]
			}
		}
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	for _, em := range emails {
		tok := makeJWT(em, "plus", "client", time.Now().Add(48*time.Hour))
		tokByEmail[em] = tok
		stub.behaviorByTok[tok] = modes[em]
		emailCopy := em
		if _, _, err := repo.SaveAccounts(context.Background(), []repository.Account{{
			AccessToken: tok, Email: &emailCopy, Type: "plus", Status: "正常", CreatedAt: nowStr,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	images := NewImageService(repo, cfg)
	images.root = t.TempDir()
	ai := NewAIService(accounts, nil, images, NewLogService(repo), proxy, cfg)
	return accounts, ai, stub, tokByEmail
}

// 端到端验证：账号1 触发“套餐额度不足（17:11后）” -> 设生图冷却并秒切账号2 成功，不再误报 400！
func TestWebPlanQuotaAutoSwitchAndCooldown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	accounts, ai, _, toks := setupMultiWebAI(t, map[string]string{
		"1-limited@test": "quota_text",
		"2-healthy@test": "ok",
	})
	identity := Identity{ID: "u1", Routes: []string{"web"}}
	call := ai.logs.NewCallLog(identity, "/v1/images/generations", "gpt-image-2.6", "test", "p", time.Now())
	res, err := ai.Images(ctx, ImageRequest{Count: 1, Model: "gpt-image-2.6", Prompt: "draw"}, call)
	if err != nil || len(res) != 1 {
		t.Fatalf("expected auto failover to healthy account, got res=%d err=%v", len(res), err)
	}
	a1, _ := accounts.Account(ctx, toks["1-limited@test"])
	if a1.ImageCooldownUntil <= time.Now().Unix() {
		t.Fatalf("expected account 1 in image cooldown, got %+v", a1)
	}
	if a1.Status != "正常" {
		t.Fatalf("persistent DB status must remain 正常, got %q", a1.Status)
	}
}

// 端到端验证：账号1 撞 /backend-api/files 429 上传限流 -> 图生图自动切账号2成功，但账号1仍可跑纯文生图！
func TestWebUpload429SwitchesEditButKeepsTextToImage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	accounts, ai, _, toks := setupMultiWebAI(t, map[string]string{
		"1-up429@test":   "upload_429",
		"2-healthy@test": "ok",
	})
	pngBytes, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	identity := Identity{ID: "u1", Routes: []string{"web"}}
	call := ai.logs.NewCallLog(identity, "/v1/images/edits", "gpt-image-2.6", "edit", "p", time.Now())
	res, err := ai.Images(ctx, ImageRequest{Count: 1, Model: "gpt-image-2.6", Prompt: "edit", Images: [][]byte{pngBytes}}, call)
	if err != nil || len(res) != 1 {
		t.Fatalf("expected edit failover after upload 429, got res=%d err=%v", len(res), err)
	}
	a1, _ := accounts.Account(ctx, toks["1-up429@test"])
	if a1.UploadCooldownUntil <= time.Now().Unix() || a1.ImageCooldownUntil != 0 {
		t.Fatalf("expected only upload cooldown on a1, got %+v", a1)
	}
	// 禁用账号2，验证账号1仍可跑纯文生图（不带图）
	_, _ = accounts.Update(ctx, toks["2-healthy@test"], map[string]any{"status": "禁用"})
	call2 := ai.logs.NewCallLog(identity, "/v1/images/generations", "gpt-image-2.6", "gen", "p", time.Now())
	res2, err2 := ai.Images(ctx, ImageRequest{Count: 1, Model: "gpt-image-2.6", Prompt: "text only"}, call2)
	if err2 != nil || len(res2) != 1 {
		t.Fatalf("upload-cooled account must still serve text-to-image, got err=%v", err2)
	}
}

// 端到端验证：真正的内容政策拒绝返回 400、不冷却账号、不切号重试。
func TestWebPolicyRefusalReturns400NoSwitchNoCooldown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	accounts, ai, stub, toks := setupMultiWebAI(t, map[string]string{
		"1-policy@test":  "policy",
		"2-healthy@test": "ok",
	})
	identity := Identity{ID: "u1", Routes: []string{"web"}}
	call := ai.logs.NewCallLog(identity, "/v1/images/generations", "gpt-image-2.6", "gen", "p", time.Now())
	_, err := ai.Images(ctx, ImageRequest{Count: 1, Model: "gpt-image-2.6", Prompt: "bad"}, call)
	var ie *ImageError
	if !errors.As(err, &ie) || ie.Status != 400 || ie.Code != "content_policy_violation" {
		t.Fatalf("expected 400 content_policy_violation, got %v", err)
	}
	a1, _ := accounts.Account(ctx, toks["1-policy@test"])
	if a1.ImageCooldownUntil != 0 {
		t.Fatalf("policy refusal must NOT cool down account: %+v", a1)
	}
	if stub.callsByTok[toks["2-healthy@test"]] != 0 {
		t.Fatalf("policy refusal must NOT switch to account 2")
	}
}

// 端到端验证：未知助手文案（如“好的，正在绘制”）不误判 400，继续走 PollImages 延迟取图成功！
func TestWebUnknownAssistantTextFallsThroughToPolling(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, ai, _, _ := setupMultiWebAI(t, map[string]string{
		"1-delayed@test": "delayed_text_then_img",
	})
	identity := Identity{ID: "u1", Routes: []string{"web"}}
	call := ai.logs.NewCallLog(identity, "/v1/images/generations", "gpt-image-2.6", "gen", "p", time.Now())
	res, err := ai.Images(ctx, ImageRequest{Count: 1, Model: "gpt-image-2.6", Prompt: "draw"}, call)
	if err != nil || len(res) != 1 {
		t.Fatalf("delayed image after conversational text should succeed via polling, got err=%v", err)
	}
}

type route401Stub struct {
	tls_client.HttpClient
	mu            sync.Mutex
	behaviorByTok map[string]string // "401" | "ok"
}

func (s *route401Stub) Do(req *http.Request) (*http.Response, error) {
	tok := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	mode := s.behaviorByTok[tok]
	s.mu.Unlock()

	pngB64 := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	pngBytes, _ := base64.StdEncoding.DecodeString(pngB64)

	switch req.URL.Path {
	case "/backend-api/codex/responses":
		if mode == "401" {
			return &http.Response{StatusCode: 401, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"detail":"token expired"}`))}, nil
		}
		sse := fmt.Sprintf("data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"image_generation_call\",\"result\":%q}}\n\ndata: [DONE]\n", pngB64)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sse))}, nil
	case "/":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("<html></html>"))}, nil
	case "/backend-api/sentinel/chat-requirements/prepare", "/backend-api/f/conversation/prepare":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	case "/backend-api/sentinel/chat-requirements/finalize":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"token":"test-only"}`))}, nil
	case "/backend-api/f/conversation":
		if mode == "401" {
			return &http.Response{StatusCode: 401, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"detail":"token expired"}`))}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: {\"conversation_id\":\"cid-ok\"}\n\ndata: [DONE]\n"))}, nil
	case "/backend-api/conversations/cid-ok":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"messages":[{"author":{"role":"tool"},"content":{"parts":[{"content_type":"image_asset_pointer","metadata":{"generation":true},"asset_pointer":"file-service://mock-file"}]}}]}`))}, nil
	case "/backend-api/files/download/mock-file":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"download_url":"https://unit.invalid/fixture"}`))}, nil
	case "/fixture":
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(pngBytes)))}, nil
	default:
		return nil, fmt.Errorf("unexpected endpoint %s", req.URL.Path)
	}
}

// 验证 P1-1：Codex 与 Web 两条生图线路遇到上游 401 且 OAuth 刷新遭遇瞬时网络/代理错误（authFailed=false）时，
// 绝不删除账号或标异常（即使开启 AutoRemoveInvalid），且保留 retryable=true 允许换号重试成功。
func TestGenerateImage401RefreshNetworkErrorPreservesHealthyAccount(t *testing.T) {
	routes := []struct {
		name     string
		route    string
		isCodex  bool
		clientID string
	}{
		{name: "codex", route: "codex", isCodex: true, clientID: codexClientID},
		{name: "web", route: "web", isCodex: false, clientID: "client-web"},
	}

	for _, rt := range routes {
		for _, autoRemove := range []bool{true, false} {
			subName := fmt.Sprintf("%s_autoRemove_%v", rt.name, autoRemove)
			t.Run(subName, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()

				repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "p1_1.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer repo.Close()

				cfg := &config.Config{
					DefaultModel:   "gpt-5.3",
					ImageModelName: "gpt-image-2.6",
					Account:        config.AccountSettings{AutoRemoveInvalid: autoRemove},
					Image: config.ImageSettings{
						CodexModel:             "gpt-5.3-codex",
						CodexImageModel:        "gpt-image-1.5",
						AccountConcurrency:     3,
						AccountRetries:         2,
						PollTimeoutSeconds:     2,
						PollIntervalSeconds:    0.05,
						PollInitialWaitSeconds: 0.01,
					},
				}
				proxy := NewProxyService(cfg)
				stub := &route401Stub{behaviorByTok: map[string]string{}}
				proxy.tlsClient["|300"] = stub
				proxy.tlsClient["|1200"] = stub
				// OAuth 刷新模拟瞬时代理/网络超时（authFailed == false）
				proxy.clients[""] = &stdhttp.Client{
					Transport: oauthTransportFunc(func(r *stdhttp.Request) (*stdhttp.Response, error) {
						return nil, errors.New("proxy dial timeout")
					}),
				}

				email1 := "1-transient401@example.test"
				email2 := "2-healthy@example.test"
				tok1 := makeJWT(email1, "plus", rt.clientID, time.Now().Add(48*time.Hour))
				tok2 := makeJWT(email2, "plus", rt.clientID, time.Now().Add(48*time.Hour))
				stub.behaviorByTok[tok1] = "401"
				stub.behaviorByTok[tok2] = "ok"

				nowStr := time.Now().UTC().Format(time.RFC3339)
				if _, _, err := repo.SaveAccounts(ctx, []repository.Account{
					{AccessToken: tok1, RefreshToken: "rt-1", Email: &email1, Type: "plus", IsCodex: rt.isCodex, Status: "正常", CreatedAt: nowStr},
					{AccessToken: tok2, RefreshToken: "rt-2", Email: &email2, Type: "plus", IsCodex: rt.isCodex, Status: "正常", CreatedAt: nowStr},
				}); err != nil {
					t.Fatal(err)
				}

				accounts := NewAccountService(repo, proxy)
				images := NewImageService(repo, cfg)
				images.root = t.TempDir()
				logs := NewLogService(repo)
				ai := NewAIService(accounts, nil, images, logs, proxy, cfg)

				ident := Identity{ID: "u1", Routes: []string{rt.route}}
				call := logs.NewCallLog(ident, "/v1/images/generations", "gpt-image-2.6", "gen", "draw", time.Now())

				// 1. 直接验证单次 generateImage 返回 retryable=true 且不误删/不标异常账号1
				_, acctID, _, retryable, genErr := ai.generateImage(ctx, ImageRequest{Count: 1, Model: "gpt-image-2.6", Prompt: "draw"}, call, 0, nil)
				if genErr == nil || !retryable || acctID == 0 {
					t.Fatalf("expected retryable error on transient 401 refresh failure: acctID=%d retryable=%v err=%v", acctID, retryable, genErr)
				}
				a1, err := repo.AccountByEmail(ctx, email1)
				if err != nil {
					t.Fatalf("account 1 must NOT be deleted on transient refresh error: %v", err)
				}
				if a1.Status != "正常" {
					t.Fatalf("account 1 status = %q, want 正常", a1.Status)
				}

				// 2. 验证完整 Images 流程自动换号到账号2并成功出图，且账号1仍保持健康
				call2 := logs.NewCallLog(ident, "/v1/images/generations", "gpt-image-2.6", "gen", "draw", time.Now())
				res, err := ai.Images(ctx, ImageRequest{Count: 1, Model: "gpt-image-2.6", Prompt: "draw"}, call2)
				if err != nil || len(res) != 1 {
					t.Fatalf("expected failover to account 2 to succeed, got res=%d err=%v", len(res), err)
				}
				a1After, err := repo.AccountByEmail(ctx, email1)
				if err != nil {
					t.Fatalf("account 1 must still exist after failover: %v", err)
				}
				if a1After.Status != "正常" {
					t.Fatalf("account 1 status after failover = %q, want 正常", a1After.Status)
				}
			})
		}
	}
}
