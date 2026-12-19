package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	stdhttp "net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	http "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
)

type quotaStub struct {
	tls_client.HttpClient
	body func() string
}

func (s *quotaStub) Do(req *http.Request) (*http.Response, error) {
	switch req.URL.Path {
	case "/backend-api/conversation/init":
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(s.body()))}, nil
	case "/backend-api/accounts/check/v4-2023-04-27":
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"accounts":{"default":{"account":{"account_id":"acct-1","plan_type":"plus"},"entitlement":{"has_active_subscription":true}}}}`))}, nil
	default:
		return nil, fmt.Errorf("unexpected endpoint %s", req.URL.Path)
	}
}

func observeQuota(remaining int, reset string) string {
	return fmt.Sprintf(`{"limits_progress":[{"feature_name":"image_gen","remaining":%d,"reset_after":%q}]}`, remaining, reset)
}

func makeJWT(email, plan, clientID string, exp time.Time) string {
	claims := map[string]any{
		"https://api.openai.com/auth":    map[string]any{"chatgpt_plan_type": plan},
		"https://api.openai.com/profile": map[string]any{"email": email},
		"exp":                            exp.Unix(),
	}
	if clientID != "" {
		claims["client_id"] = clientID
	}
	b, _ := json.Marshal(claims)
	return "header." + base64.RawURLEncoding.EncodeToString(b) + ".signature"
}

func quotaFixture(t *testing.T, body func() string) (*AccountService, string, string) {
	t.Helper()
	db := filepath.Join(t.TempDir(), "quota.db")
	repo, err := repository.Open("sqlite:///" + db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	cfg := &config.Config{Image: config.ImageSettings{AccountConcurrency: 4, AccountRetries: 2, PollTimeoutSeconds: 1, PollIntervalSeconds: 0.1}}
	proxy := NewProxyService(cfg)
	proxy.tlsClient["|300"] = &quotaStub{body: body}
	s := NewAccountService(repo, proxy)
	tok := makeJWT("quota@example.test", "plus", "client-test", time.Now().Add(48*time.Hour))
	if _, _, n, fail, err := s.Add(context.Background(), []repository.Account{{AccessToken: tok}}); err != nil || n != 1 || len(fail) != 0 {
		t.Fatalf("add: refreshed=%d fail=%v err=%v", n, fail, err)
	}
	return s, tok, db
}

// 验证账号可突破 120 张持续生图（不再被本地 120 硬锁），且冷却与今日计数在重启后持久保留。
func TestUnlimitedBeyond120AndCooldownPersistence(t *testing.T) {
	ctx := context.Background()
	reset := time.Now().UTC().Add(24 * time.Hour)
	s, tok, db := quotaFixture(t, func() string { return observeQuota(120, reset.Format(time.RFC3339Nano)) })

	// 连续成功 135 次，即使超过 120 依然保持 正常 且可继续抢占
	for i := 0; i < 135; i++ {
		lease, err := s.AcquireImageLease(ctx, []string{"web"}, nil, true, nil)
		if err != nil {
			t.Fatalf("iteration %d failed unexpectedly: %v", i, err)
		}
		s.FinishImageLease(ctx, lease, repository.ImageOutcome{Kind: repository.ImageOutcomeSuccess})
	}
	a, err := s.Account(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != "正常" || a.Success != 135 || a.TodayImageCount(time.Now().UTC()) != 135 {
		t.Fatalf("account after 135 successes: %+v", a)
	}

	// 触发一次生图冷却后，手动刷新不会覆盖冷却，且重启打开数据库后冷却仍然生效
	lease, err := s.AcquireImageLease(ctx, []string{"web"}, nil, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().UTC().Add(30 * time.Minute).Unix()
	s.FinishImageLease(ctx, lease, repository.ImageOutcome{Kind: repository.ImageOutcomeImageCooldown, CooldownUntil: until, Reason: "生图额度不足"})

	if _, err := s.RefreshQuota(ctx, tok); err != nil {
		t.Fatal(err)
	}
	reopened, err := repository.Open("sqlite:///" + db)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	persisted, err := reopened.AccountByEmail(ctx, "quota@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if persisted.ImageCooldownUntil != until || persisted.Status != "正常" {
		t.Fatalf("cooldown not preserved across refresh/reopen: %+v", persisted)
	}

	// 显式解除冷却后立即恢复可用
	cleared, err := s.ClearCooldown(ctx, tok)
	if err != nil || cleared.ImageCooldownUntil != 0 {
		t.Fatalf("ClearCooldown failed: cleared=%+v err=%v", cleared, err)
	}
	if _, err := s.AcquireImageLease(ctx, []string{"web"}, nil, true, nil); err != nil {
		t.Fatalf("expected account available after ClearCooldown, got %v", err)
	}
}

// 验证并发 OAuth 刷新严格串行化（5 并发仅触发 1 次 /oauth/token）且网络超时绝不误标异常。
type oauthTransportFunc func(*stdhttp.Request) (*stdhttp.Response, error)

func (f oauthTransportFunc) RoundTrip(r *stdhttp.Request) (*stdhttp.Response, error) { return f(r) }

func TestConcurrentOAuthRefreshSerializedAndNoFalseAbnormal(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "oauth.db")
	repo, err := repository.Open("sqlite:///" + db)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	cfg := &config.Config{
		Account: config.AccountSettings{AutoRemoveInvalid: false},
		Image:   config.ImageSettings{AccountConcurrency: 4},
	}
	proxy := NewProxyService(cfg)
	var calls atomic.Int32
	oldTok := makeJWT("oauth@example.test", "free", "app_client", time.Now().Add(time.Hour))
	newTok := makeJWT("oauth@example.test", "plus", "app_client", time.Now().Add(48*time.Hour))
	proxy.clients[""] = &stdhttp.Client{
		Transport: oauthTransportFunc(func(r *stdhttp.Request) (*stdhttp.Response, error) {
			calls.Add(1)
			time.Sleep(50 * time.Millisecond)
			body := fmt.Sprintf(`{"access_token":%q,"refresh_token":"rt-new"}`, newTok)
			return &stdhttp.Response{StatusCode: 200, Header: stdhttp.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	}
	s := NewAccountService(repo, proxy)
	email := "oauth@example.test"
	if _, _, err := repo.SaveAccounts(ctx, []repository.Account{{
		AccessToken: oldTok, RefreshToken: "rt-old", Email: &email, Type: "free", Status: "正常", CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}}); err != nil {
		t.Fatal(err)
	}

	lease := repository.ImageLease{AccountID: 1, Email: email, AccessToken: oldTok}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got, authFailed, err := s.RefreshTokenAfter401(ctx, lease)
			if err != nil || authFailed || got != newTok {
				t.Errorf("got=%q authFailed=%v err=%v", got, authFailed, err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 /oauth/token request across 5 concurrent 401s, got %d", calls.Load())
	}
	after, _ := repo.AccountByEmail(ctx, email)
	if after.AccessToken != newTok || after.RefreshToken != "rt-new" || after.Type != "plus" {
		t.Fatalf("updated account mismatch: %+v", after)
	}

	// 网络超时绝不能返回 authFailed=true 或把账号标为 异常
	proxy.clients[""] = &stdhttp.Client{
		Transport: oauthTransportFunc(func(r *stdhttp.Request) (*stdhttp.Response, error) {
			return nil, context.DeadlineExceeded
		}),
	}
	_, authFailed, err := s.RefreshTokenAfter401(ctx, repository.ImageLease{AccountID: after.ID, Email: email, AccessToken: newTok})
	if err == nil || authFailed {
		t.Fatalf("network timeout must return authFailed=false: authFailed=%v err=%v", authFailed, err)
	}
	stillOK, _ := repo.AccountByEmail(ctx, email)
	if stillOK.Status != "正常" {
		t.Fatalf("network timeout must not mark account abnormal: %+v", stillOK)
	}
}

func TestOAuthRefreshErrorTruncationPreservesValidUTF8(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "oauth_utf8.db")
	repo, err := repository.Open("sqlite:///" + db)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	cfg := &config.Config{Image: config.ImageSettings{AccountConcurrency: 2}}
	proxy := NewProxyService(cfg)
	email := "utf8-oauth@example.test"
	tok := makeJWT(email, "plus", "app_client", time.Now().Add(time.Hour))
	if _, _, err := repo.SaveAccounts(ctx, []repository.Account{{
		AccessToken:  tok,
		RefreshToken: "rt-utf8",
		Email:        &email,
		Type:         "plus",
		Status:       "正常",
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
	}}); err != nil {
		t.Fatal(err)
	}
	acct, err := repo.AccountByEmail(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	s := NewAccountService(repo, proxy)

	cases := []struct {
		name           string
		desc           string
		wantDetailRune int
	}{
		{
			name:           "long chinese error_description truncated to 300 runes",
			desc:           "a" + strings.Repeat("刷新令牌失败说明", 60),
			wantDetailRune: 300,
		},
		{
			name:           "mixed ascii and chinese over 300 bytes under 300 runes",
			desc:           "x" + strings.Repeat("错", 110),
			wantDetailRune: 111,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload, _ := json.Marshal(map[string]any{"error_description": tc.desc})
			proxy.clients[""] = &stdhttp.Client{
				Transport: oauthTransportFunc(func(r *stdhttp.Request) (*stdhttp.Response, error) {
					return &stdhttp.Response{
						StatusCode: stdhttp.StatusBadRequest,
						Header:     stdhttp.Header{},
						Body:       io.NopCloser(strings.NewReader(string(payload))),
					}, nil
				}),
			}
			_, authFailed, refreshErr := s.RefreshTokenAfter401(ctx, repository.ImageLease{
				AccountID:   acct.ID,
				Email:       email,
				AccessToken: tok,
			})
			if refreshErr == nil || !authFailed {
				t.Fatalf("expected definitive auth error, got authFailed=%v err=%v", authFailed, refreshErr)
			}
			errText := refreshErr.Error()
			if !utf8.ValidString(errText) {
				t.Fatalf("refresh error is invalid UTF-8: %q", errText)
			}
			const prefix = "oauth_refresh_http_400: "
			if !strings.HasPrefix(errText, prefix) {
				t.Fatalf("unexpected error prefix: %q", errText)
			}
			detail := strings.TrimPrefix(errText, prefix)
			if n := utf8.RuneCountInString(detail); n != tc.wantDetailRune {
				t.Fatalf("detail rune count = %d, want %d", n, tc.wantDetailRune)
			}
			saved, err := repo.AccountByEmail(ctx, email)
			if err != nil {
				t.Fatal(err)
			}
			if saved.LastError == nil || !utf8.ValidString(*saved.LastError) || *saved.LastError != errText {
				t.Fatalf("persisted LastError invalid or mismatch: %#v", saved.LastError)
			}
		})
	}
}
