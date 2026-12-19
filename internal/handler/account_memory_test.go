package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func makeMemoryTestJWT(email, accountID, clientID string, exp time.Time) string {
	claims := map[string]any{
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type":  "plus",
			"chatgpt_account_id": accountID,
		},
		"https://api.openai.com/profile": map[string]any{
			"email": email,
		},
		"exp": exp.Unix(),
	}
	if clientID != "" {
		claims["client_id"] = clientID
	}
	b, _ := json.Marshal(claims)
	return "h." + base64.RawURLEncoding.EncodeToString(b) + ".s"
}

type accountMemoryTestEnv struct {
	engine      *gin.Engine
	repo        *repository.Repository
	accountSvc  *service.AccountService
	adminHeader string
	userHeader  string
}

func setupAccountMemoryEnv(t *testing.T, backendURL, oauthURL string) *accountMemoryTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	t.Chdir(t.TempDir())
	t.Setenv("CHATGPT2API_AUTH_KEY", "admin-secret")
	t.Setenv("DATABASE_URL", "sqlite:///data/memory_test.db")

	if err := os.WriteFile("config.yaml", []byte("image:\n  account_concurrency: 2\naccount:\n  auto_remove_invalid: false\n"), 0600); err != nil {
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
	t.Cleanup(func() { _ = repo.Close() })

	userKey := "sk-non-admin-user-key"
	if err := repo.SaveAPIKey(context.Background(), repository.APIKey{
		ID:        "key-user-1",
		Key:       userKey,
		Name:      "normal-user",
		Role:      "user",
		Enabled:   true,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	proxySvc := service.NewProxyService(cfg)
	accountSvc := service.NewAccountService(repo, proxySvc).WithUpstreamBaseURLs(backendURL, oauthURL)
	authSvc := service.NewAuthService(repo, cfg.APIKey)

	engine := gin.New()
	admin := engine.Group("/api", Identity(authSvc), Admin)
	NewAccountHandler(accountSvc).RegisterRoutes(admin)

	return &accountMemoryTestEnv{
		engine:      engine,
		repo:        repo,
		accountSvc:  accountSvc,
		adminHeader: "Bearer admin-secret",
		userHeader:  "Bearer " + userKey,
	}
}

func doJSONRequest(engine *gin.Engine, method, path, auth string, body any) *httptest.ResponseRecorder {
	var reader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func TestAccountMemoryAndClearConversationsHappyPath(t *testing.T) {
	var mu sync.Mutex
	memoryState := true
	clearedCount := 0
	var gotAccountIDs []string

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotAccountIDs = append(gotAccountIDs, r.Header.Get("ChatGPT-Account-ID"))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/backend-api/settings/user":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"settings": map[string]any{
					"m3m":           memoryState,
					"m3m_opted_out": !memoryState,
				},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/backend-api/settings/account_user_setting":
			if r.URL.Query().Get("feature") != "m3m" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			memoryState = r.URL.Query().Get("value") == "true"
			_ = json.NewEncoder(w).Encode(map[string]any{"m3m": memoryState})
		case r.Method == http.MethodPatch && r.URL.Path == "/backend-api/conversations":
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload["is_visible"] != false {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			clearedCount++
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer backend.Close()

	env := setupAccountMemoryEnv(t, backend.URL, "")
	email := "mem@example.com"
	token := makeMemoryTestJWT(email, "acct-001", "app_client", time.Now().Add(48*time.Hour))
	if _, _, err := env.repo.SaveAccounts(context.Background(), []repository.Account{{
		AccessToken: token,
		Email:       &email,
		AccountID:   "acct-001",
		Type:        "plus",
		Status:      "正常",
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}}); err != nil {
		t.Fatal(err)
	}

	// 1. Query memory (initial: true)
	rec := doJSONRequest(env.engine, http.MethodPost, "/api/accounts/memory/query", env.adminHeader, map[string]any{"access_token": token})
	if rec.Code != http.StatusOK {
		t.Fatalf("query status=%d body=%s", rec.Code, rec.Body.String())
	}
	var queryResp struct {
		MemoryEnabled  bool            `json:"memory_enabled"`
		MemoryOptedOut *bool           `json:"memory_opted_out"`
		Item           AccountResponse `json:"item"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &queryResp); err != nil {
		t.Fatal(err)
	}
	if !queryResp.MemoryEnabled || queryResp.MemoryOptedOut == nil || *queryResp.MemoryOptedOut != false || queryResp.Item.AccessToken != token {
		t.Fatalf("unexpected query resp: %+v", queryResp)
	}

	// 2. Turn memory OFF
	rec = doJSONRequest(env.engine, http.MethodPost, "/api/accounts/memory/update", env.adminHeader, map[string]any{"access_token": token, "enabled": false})
	if rec.Code != http.StatusOK {
		t.Fatalf("update off status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &queryResp); err != nil {
		t.Fatal(err)
	}
	if queryResp.MemoryEnabled {
		t.Fatalf("expected memory_enabled=false, got true")
	}

	// 3. Turn memory ON
	rec = doJSONRequest(env.engine, http.MethodPost, "/api/accounts/memory/update", env.adminHeader, map[string]any{"access_token": token, "enabled": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("update on status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &queryResp); err != nil {
		t.Fatal(err)
	}
	if !queryResp.MemoryEnabled {
		t.Fatalf("expected memory_enabled=true, got false")
	}

	// 4. Clear all conversations
	rec = doJSONRequest(env.engine, http.MethodPost, "/api/accounts/conversations/clear", env.adminHeader, map[string]any{"access_token": token})
	if rec.Code != http.StatusOK {
		t.Fatalf("clear status=%d body=%s", rec.Code, rec.Body.String())
	}
	var clearResp struct {
		Cleared bool            `json:"cleared"`
		Item    AccountResponse `json:"item"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &clearResp); err != nil {
		t.Fatal(err)
	}
	if !clearResp.Cleared || clearedCount != 1 {
		t.Fatalf("unexpected clear resp=%+v clearedCount=%d", clearResp, clearedCount)
	}
	for _, id := range gotAccountIDs {
		if id != "acct-001" {
			t.Fatalf("expected ChatGPT-Account-ID=acct-001, got %q", id)
		}
	}
}

func TestAccountMemory401RefreshRetryAndNetworkSafety(t *testing.T) {
	email := "refresh@example.com"
	oldToken := makeMemoryTestJWT(email, "acct-ref", "client-123", time.Now().Add(48*time.Hour))
	newToken := makeMemoryTestJWT(email, "acct-ref", "client-123", time.Now().Add(96*time.Hour))

	var oauthMode string
	var oauthCalls int
	oauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oauthCalls++
		switch oauthMode {
		case "ok":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  newToken,
				"refresh_token": "rt-new",
			})
		case "transient":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`bad gateway`))
		case "revoked":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"refresh token revoked"}`))
		}
	}))
	defer oauth.Close()

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+newToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"token expired"}`))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/backend-api/settings/user" {
			_ = json.NewEncoder(w).Encode(map[string]any{"settings": map[string]any{"m3m": false}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer backend.Close()

	env := setupAccountMemoryEnv(t, backend.URL, oauth.URL)
	if _, _, err := env.repo.SaveAccounts(context.Background(), []repository.Account{{
		AccessToken:  oldToken,
		RefreshToken: "rt-old",
		Email:        &email,
		AccountID:    "acct-ref",
		Type:         "plus",
		Status:       "正常",
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
	}}); err != nil {
		t.Fatal(err)
	}

	// Case A: OAuth 502 transient glitch must NOT mark account abnormal.
	oauthMode = "transient"
	rec := doJSONRequest(env.engine, http.MethodPost, "/api/accounts/memory/query", env.adminHeader, map[string]any{"access_token": oldToken})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("transient refresh expected 500, got %d body=%s", rec.Code, rec.Body.String())
	}
	acct, err := env.repo.AccountByEmail(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	if acct.Status != "正常" {
		t.Fatalf("transient oauth error falsely changed status to %q", acct.Status)
	}

	// Case B: OAuth refresh succeeds -> retries once with newToken -> returns 200 and updated item.
	oauthMode = "ok"
	rec = doJSONRequest(env.engine, http.MethodPost, "/api/accounts/memory/query", env.adminHeader, map[string]any{"access_token": oldToken})
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh retry expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		MemoryEnabled bool            `json:"memory_enabled"`
		Item          AccountResponse `json:"item"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.MemoryEnabled != false || resp.Item.AccessToken != newToken {
		t.Fatalf("unexpected retry response: %+v", resp)
	}
	acct, _ = env.repo.AccountByEmail(context.Background(), email)
	if acct.AccessToken != newToken || acct.RefreshToken != "rt-new" || acct.Status != "正常" {
		t.Fatalf("unexpected persisted account after refresh: %+v", acct)
	}

	// Case C: Definitive auth failure (invalid_grant) marks account abnormal with Chinese error.
	deadEmail := "dead@example.com"
	deadToken := makeMemoryTestJWT(deadEmail, "acct-dead", "client-123", time.Now().Add(48*time.Hour))
	if _, _, err := env.repo.SaveAccounts(context.Background(), []repository.Account{{
		AccessToken:  deadToken,
		RefreshToken: "rt-dead",
		Email:        &deadEmail,
		AccountID:    "acct-dead",
		Type:         "free",
		Status:       "正常",
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
	}}); err != nil {
		t.Fatal(err)
	}
	oauthMode = "revoked"
	rec = doJSONRequest(env.engine, http.MethodPost, "/api/accounts/memory/query", env.adminHeader, map[string]any{"access_token": deadToken})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("revoked expected 500, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("账号令牌已失效")) {
		t.Fatalf("expected Chinese invalid token message, got %s", rec.Body.String())
	}
	deadAcct, _ := env.repo.AccountByEmail(context.Background(), deadEmail)
	if deadAcct.Status != "异常" {
		t.Fatalf("expected dead account status=异常, got %q", deadAcct.Status)
	}
	if oauthCalls < 3 {
		t.Fatalf("expected >=3 oauth calls, got %d", oauthCalls)
	}
}

func TestAccountMemoryAuthAndValidation(t *testing.T) {
	env := setupAccountMemoryEnv(t, "", "")
	missingToken := makeMemoryTestJWT("nobody@example.com", "acct-none", "", time.Now().Add(48*time.Hour))

	endpoints := []struct {
		path string
		body map[string]any
	}{
		{"/api/accounts/memory/query", map[string]any{"access_token": missingToken}},
		{"/api/accounts/memory/update", map[string]any{"access_token": missingToken, "enabled": false}},
		{"/api/accounts/conversations/clear", map[string]any{"access_token": missingToken}},
	}

	for _, ep := range endpoints {
		// 1. Unauthenticated -> 401
		rec := doJSONRequest(env.engine, http.MethodPost, ep.path, "", ep.body)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauth status=%d, want 401", ep.path, rec.Code)
		}
		// 2. Non-admin user -> 403
		rec = doJSONRequest(env.engine, http.MethodPost, ep.path, env.userHeader, ep.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s non-admin status=%d, want 403", ep.path, rec.Code)
		}
		// 3. Missing access_token -> 400
		rec = doJSONRequest(env.engine, http.MethodPost, ep.path, env.adminHeader, map[string]any{})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s empty body status=%d, want 400", ep.path, rec.Code)
		}
		// 4. Non-existent account -> 404
		rec = doJSONRequest(env.engine, http.MethodPost, ep.path, env.adminHeader, ep.body)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s missing account status=%d, want 404", ep.path, rec.Code)
		}
	}

	// 5. Missing enabled boolean on memory/update -> 400
	rec := doJSONRequest(env.engine, http.MethodPost, "/api/accounts/memory/update", env.adminHeader, map[string]any{"access_token": missingToken})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing enabled status=%d, want 400 body=%s", rec.Code, rec.Body.String())
	}
}
