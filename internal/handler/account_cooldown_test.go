package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func makeHandlerJWT(email, plan string) string {
	b, _ := json.Marshal(map[string]any{
		"https://api.openai.com/auth":    map[string]any{"chatgpt_plan_type": plan},
		"https://api.openai.com/profile": map[string]any{"email": email},
		"exp":                            time.Now().Add(48 * time.Hour).Unix(),
	})
	return "h." + base64.RawURLEncoding.EncodeToString(b) + ".s"
}

func TestAccountCooldownHandlersAndCapacity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Chdir(t.TempDir())
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-admin")
	t.Setenv("DATABASE_URL", "sqlite:///data/test.db")

	if err := os.WriteFile("config.yaml", []byte("image:\n  account_concurrency: 3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load("config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	repo, err := repository.Open(cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	ePlus, eFree := "plus@example.com", "free@example.com"
	tokPlus, tokFree := makeHandlerJWT(ePlus, "plus"), makeHandlerJWT(eFree, "free")
	nowStr := time.Now().UTC().Format(time.RFC3339)
	if _, _, err := repo.SaveAccounts(context.Background(), []repository.Account{
		{AccessToken: tokPlus, Email: &ePlus, Type: "plus", Status: "正常", CreatedAt: nowStr},
		{AccessToken: tokFree, Email: &eFree, Type: "free", Status: "正常", CreatedAt: nowStr},
	}); err != nil {
		t.Fatal(err)
	}

	coolUntil := time.Now().UTC().Add(30 * time.Minute).Unix()
	if _, err := repo.UpdateAccount(context.Background(), ePlus, map[string]any{
		"upload_cooldown_until": coolUntil,
		"cooldown_reason":       "文件上传限流",
	}); err != nil {
		t.Fatal(err)
	}

	proxyService := service.NewProxyService(cfg)
	accountService := service.NewAccountService(repo, proxyService)
	authService := service.NewAuthService(repo, cfg.APIKey)

	engine := gin.New()
	idMW := Identity(authService)
	admin := engine.Group("/api", idMW, Admin)
	NewAccountHandler(accountService).RegisterRoutes(admin)

	// 1. Plus plan capacity with upload required is 0 while plus account is in upload cooldown.
	if capPlus, err := accountService.ImageCapacity(context.Background(), []string{"web"}, []string{"plus"}, true); err != nil || capPlus != 0 {
		t.Fatalf("plus upload capacity=%d err=%v, want 0", capPlus, err)
	}

	// 2. GET /api/accounts?status=上传冷却 exposes effective_status and cooldown fields.
	reqList := httptest.NewRequest(http.MethodGet, "/api/accounts?status=%E4%B8%8A%E4%BC%A0%E5%86%B7%E5%8D%B4", nil)
	reqList.Header.Set("Authorization", "Bearer test-admin")
	recList := httptest.NewRecorder()
	engine.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", recList.Code, recList.Body.String())
	}
	var listResp struct {
		Items []AccountResponse `json:"items"`
		Total int64             `json:"total"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Total != 1 || len(listResp.Items) != 1 || listResp.Items[0].EffectiveStatus != "上传冷却" || listResp.Items[0].CooldownKind != "upload" {
		t.Fatalf("unexpected list response: %+v", listResp)
	}

	// 3. Reject manual status="限流" update.
	badBody, _ := json.Marshal(map[string]any{"access_token": tokPlus, "status": "限流"})
	reqBad := httptest.NewRequest(http.MethodPost, "/api/accounts/update", bytes.NewReader(badBody))
	reqBad.Header.Set("Authorization", "Bearer test-admin")
	reqBad.Header.Set("Content-Type", "application/json")
	recBad := httptest.NewRecorder()
	engine.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for manual status=限流, got %d body=%s", recBad.Code, recBad.Body.String())
	}

	// 4. Editing proxy with status="正常" must preserve active cooldown.
	editBody, _ := json.Marshal(map[string]any{"access_token": tokPlus, "status": "正常", "proxy": "http://127.0.0.1:8888"})
	reqEdit := httptest.NewRequest(http.MethodPost, "/api/accounts/update", bytes.NewReader(editBody))
	reqEdit.Header.Set("Authorization", "Bearer test-admin")
	reqEdit.Header.Set("Content-Type", "application/json")
	recEdit := httptest.NewRecorder()
	engine.ServeHTTP(recEdit, reqEdit)
	if recEdit.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", recEdit.Code, recEdit.Body.String())
	}
	afterEdit, _ := repo.AccountByEmail(context.Background(), ePlus)
	if afterEdit.UploadCooldownUntil != coolUntil || afterEdit.Proxy != "http://127.0.0.1:8888" {
		t.Fatalf("editing proxy unexpectedly altered cooldown: %+v", afterEdit)
	}

	// 5. Explicit POST /api/accounts/cooldown/clear clears cooldown and restores capacity.
	clearBody, _ := json.Marshal(map[string]any{"access_token": tokPlus})
	reqClear := httptest.NewRequest(http.MethodPost, "/api/accounts/cooldown/clear", bytes.NewReader(clearBody))
	reqClear.Header.Set("Authorization", "Bearer test-admin")
	reqClear.Header.Set("Content-Type", "application/json")
	recClear := httptest.NewRecorder()
	engine.ServeHTTP(recClear, reqClear)
	if recClear.Code != http.StatusOK {
		t.Fatalf("clear cooldown status=%d body=%s", recClear.Code, recClear.Body.String())
	}
	var clearResp struct {
		Item AccountResponse `json:"item"`
	}
	if err := json.Unmarshal(recClear.Body.Bytes(), &clearResp); err != nil {
		t.Fatal(err)
	}
	if clearResp.Item.EffectiveStatus != "正常" || clearResp.Item.UploadCooldownUntil != nil {
		t.Fatalf("expected cleared cooldown response, got %+v", clearResp.Item)
	}
	if capPlus, err := accountService.ImageCapacity(context.Background(), []string{"web"}, []string{"plus"}, true); err != nil || capPlus != 3 {
		t.Fatalf("after clear cooldown, plus capacity=%d err=%v, want 3", capPlus, err)
	}
}
