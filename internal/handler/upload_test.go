package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/protocol"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	buf := bytes.NewBuffer(nil)
	if err := png.Encode(buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func setupUploadTestRouter(t *testing.T) (*gin.Engine, *service.UploadService, *service.ImageService, *config.Config, string, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	repo, err := repository.Open("sqlite:///" + filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { repo.Close() })

	cfg := &config.Config{
		APIKey:      "admin-secret",
		MaxUploadMB: 50,
		Image:       config.ImageSettings{RetentionDays: 30, Storage: config.ImageStorage{Mode: "local"}},
	}
	authService := service.NewAuthService(repo, cfg.APIKey)
	userA, err := authService.Create(context.Background(), "User A", "key-user-a", []string{"free"}, []string{"web"})
	if err != nil {
		t.Fatal(err)
	}
	userB, err := authService.Create(context.Background(), "User B", "key-user-b", []string{"free"}, []string{"web"})
	if err != nil {
		t.Fatal(err)
	}

	uploadService := service.NewUploadServiceWithRoot(cfg, filepath.Join(dir, "uploads"))
	imageService := service.NewImageService(repo, cfg)
	convService := service.NewConversationService(repo)

	engine := gin.New()
	engine.Use(gin.Recovery(), LimitBody(cfg))
	api := engine.Group("/api", Identity(authService))
	NewUploadHandler(uploadService).RegisterRoutes(api)
	NewConversationHandler(convService).RegisterRoutes(api)

	return engine, uploadService, imageService, cfg, userA.Key, userB.Key
}

func multipartUploadRequest(t *testing.T, field, filename, contentType string, payload []byte, token string) *http.Request {
	t.Helper()
	body := bytes.NewBuffer(nil)
	writer := multipart.NewWriter(body)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="`+field+`"; filename="`+filename+`"`)
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/uploads", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func TestUploadHandlerAuthAndIsolation(t *testing.T) {
	engine, _, _, _, keyA, keyB := setupUploadTestRouter(t)
	pngBytes := testPNGBytes(t)

	// Unauthenticated upload is rejected
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, multipartUploadRequest(t, "file", "ref.png", "image/png", pngBytes, ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated upload, got %d", rec.Code)
	}

	// User A uploads PNG
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, multipartUploadRequest(t, "file", "ref.png", "image/png", pngBytes, keyA))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 upload, got %d: %s", rec.Code, rec.Body.String())
	}
	var uploaded service.UploadedImage
	if err := json.Unmarshal(rec.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(uploaded.URL, "/api/uploads/") || uploaded.ContentType != "image/png" {
		t.Fatalf("unexpected upload response: %#v", uploaded)
	}

	// Unauthenticated GET is rejected
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, uploaded.URL, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated get, got %d", rec.Code)
	}

	// User A reads own upload with proper headers
	req := httptest.NewRequest(http.MethodGet, uploaded.URL, nil)
	req.Header.Set("Authorization", "Bearer "+keyA)
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 owner get, got %d: %s", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Fatal("returned image bytes mismatch")
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "private") || !strings.Contains(cc, "immutable") {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", nosniff)
	}

	// User B and Admin cannot read User A's private reference image
	for _, token := range []string{keyB, "admin-secret"} {
		req = httptest.NewRequest(http.MethodGet, uploaded.URL, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec = httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for cross-user read (%s), got %d", token, rec.Code)
		}
	}

	// Conversation stored with uploaded URL contains zero Base64
	convPayload := map[string]any{
		"title": "修图测试",
		"type":  "image",
		"model": "gpt-image-2.6",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "改成夜景"},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": uploaded.URL}},
				},
			},
		},
		"extra": map[string]any{},
	}
	rawConv, _ := json.Marshal(convPayload)
	req = httptest.NewRequest(http.MethodPost, "/api/conversations", bytes.NewReader(rawConv))
	req.Header.Set("Authorization", "Bearer "+keyA)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create conversation failed: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "data:image") {
		t.Fatalf("conversation response unexpectedly contains base64: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), uploaded.URL) {
		t.Fatalf("conversation response missing uploaded URL: %s", rec.Body.String())
	}
}

func TestUploadHandlerValidationAndPathTraversal(t *testing.T) {
	engine, _, _, _, keyA, _ := setupUploadTestRouter(t)

	// Fake PNG (HTML payload with image/png header) -> 400
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, multipartUploadRequest(t, "file", "evil.png", "image/png", []byte("<html><script>alert(1)</script></html>"), keyA))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for fake png, got %d: %s", rec.Code, rec.Body.String())
	}

	// Empty file -> 400
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, multipartUploadRequest(t, "file", "empty.png", "image/png", nil, keyA))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty upload, got %d", rec.Code)
	}

	// Oversized file (> 10MB) -> 413
	rec = httptest.NewRecorder()
	engine.ServeHTTP(rec, multipartUploadRequest(t, "file", "huge.png", "image/png", make([]byte, service.MaxReferenceImageBytes+1), keyA))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >10MB upload, got %d: %s", rec.Code, rec.Body.String())
	}

	// Path traversal & malformed names -> 404
	for _, target := range []string{
		"/api/uploads/%2e%2e%2fconfig.yaml",
		"/api/uploads/..%5cconfig.yaml",
		"/api/uploads/nested/path.png",
		"/api/uploads/not-a-hash.png",
		"/api/uploads/" + strings.Repeat("a", 64) + ".svg",
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Authorization", "Bearer "+keyA)
		rec = httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for %q, got %d", target, rec.Code)
		}
	}
}

func TestLocalImageResolutionForImageEditAndChat(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	cfg := &config.Config{BaseURL: "https://studio.example.com", Image: config.ImageSettings{RetentionDays: 30}}
	uploads := service.NewUploadServiceWithRoot(cfg, filepath.Join(dir, "uploads"))
	pngBytes := testPNGBytes(t)

	uploaded, err := uploads.Save("owner-a", pngBytes)
	if err != nil {
		t.Fatal(err)
	}
	resolver := newLocalImageResolver(uploads, nil, cfg)

	newCtx := func(method, target, host, ownerID string, body []byte) *gin.Context {
		req := httptest.NewRequest(method, target, bytes.NewReader(body))
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		c := testContext(req)
		if ownerID != "" {
			c.Set("identity", service.Identity{ID: ownerID, Role: "user"})
		}
		return c
	}

	// 1. /api/tasks/image-edit JSON with /api/uploads/<name> succeeds for owner-a
	editBody, _ := json.Marshal(map[string]any{
		"prompt": "改成水彩风格",
		"model":  "gpt-image-2.6",
		"size":   "1024x1024",
		"n":      1,
		"images": []any{map[string]any{"url": uploaded.URL, "filename": "cat.png"}},
	})
	req, err := parseImageRequestWithResolver(newCtx(http.MethodPost, "/api/tasks/image-edit", "localhost:3000", "owner-a", editBody), resolver)
	if err != nil {
		t.Fatalf("parseImageRequestWithResolver failed: %v", err)
	}
	if len(req.Images) != 1 || !bytes.Equal(req.Images[0], pngBytes) || req.ImageNames[0] != "cat.png" || req.ImageMIMEs[0] != "image/png" {
		t.Fatalf("unexpected resolved edit image: names=%v mimes=%v len=%d", req.ImageNames, req.ImageMIMEs, len(req.Images))
	}

	// 2. Cross-user access via /api/tasks/image-edit is rejected
	if _, err := parseImageRequestWithResolver(newCtx(http.MethodPost, "/api/tasks/image-edit", "localhost:3000", "owner-b", editBody), resolver); err == nil {
		t.Fatal("expected cross-user image-edit reference to fail")
	}

	// 3. Same-origin absolute URL (matching Request.Host or BaseURL) also resolves locally
	absBody, _ := json.Marshal(map[string]any{
		"prompt": "edit",
		"images": []any{"https://studio.example.com" + uploaded.URL},
	})
	req, err = parseImageRequestWithResolver(newCtx(http.MethodPost, "/api/tasks/image-edit", "localhost:3000", "owner-a", absBody), resolver)
	if err != nil || len(req.Images) != 1 || !bytes.Equal(req.Images[0], pngBytes) {
		t.Fatalf("expected BaseURL absolute upload URL to resolve, err=%v", err)
	}

	// 4. Legacy Base64 data URL still works alongside new URL scheme
	legacyDataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	legacyBody, _ := json.Marshal(map[string]any{
		"prompt": "retry old turn",
		"images": []any{map[string]any{"url": legacyDataURL, "filename": "old.png"}},
	})
	req, err = parseImageRequestWithResolver(newCtx(http.MethodPost, "/api/tasks/image-edit", "localhost:3000", "owner-a", legacyBody), resolver)
	if err != nil || len(req.Images) != 1 || !bytes.Equal(req.Images[0], pngBytes) {
		t.Fatalf("expected legacy base64 image to work, err=%v", err)
	}

	// 5. /v1/responses chat with image_url pointing to /api/uploads/<name>
	input := []any{
		map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": "图里有什么？"},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": uploaded.URL}},
			},
		},
	}
	messages := protocol.MessagesFromInput(input, nil)
	if err := decodeMessageImages(newCtx(http.MethodPost, "/v1/responses", "localhost:3000", "owner-a", nil), messages, resolver); err != nil {
		t.Fatalf("decodeMessageImages failed: %v", err)
	}
	parts := messages[0]["content"].([]any)
	imgPart := parts[1].(map[string]any)
	if imgPart["type"] != "image" || !bytes.Equal(imgPart["data"].([]byte), pngBytes) || imgPart["mime"] != "image/png" {
		t.Fatalf("unexpected decoded chat image part: %#v", imgPart)
	}

	// 6. Cross-user and path traversal via /v1/responses are rejected
	for _, badURL := range []string{uploaded.URL, "/api/uploads/../../config.yaml", "/images/../../config.yaml"} {
		badInput := []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": badURL}}}}}
		badMessages := protocol.MessagesFromInput(badInput, nil)
		if err := decodeMessageImages(newCtx(http.MethodPost, "/v1/responses", "localhost:3000", "owner-b", nil), badMessages, resolver); err == nil {
			t.Fatalf("expected error for %q as owner-b", badURL)
		}
	}
}

func TestLocalGeneratedImageResolution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	t.Chdir(dir)

	repo, err := repository.Open("sqlite:///" + filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	cfg := &config.Config{Image: config.ImageSettings{RetentionDays: 30, Storage: config.ImageStorage{Mode: "local"}}}
	images := service.NewImageService(repo, cfg)
	pngBytes := testPNGBytes(t)
	stored, err := images.Save(context.Background(), pngBytes, "http://localhost:3000")
	if err != nil {
		t.Fatal(err)
	}

	resolver := newLocalImageResolver(nil, images, cfg)
	input := []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": stored.URL}}}}}
	messages := protocol.MessagesFromInput(input, nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	req.Host = "localhost:3000"
	c := testContext(req)
	c.Set("identity", service.Identity{ID: "owner-a", Role: "user"})

	if err := decodeMessageImages(c, messages, resolver); err != nil {
		t.Fatalf("expected same-host /images/ URL to resolve locally, got %v", err)
	}
	parts := messages[0]["content"].([]any)
	imgPart := parts[0].(map[string]any)
	if !bytes.Equal(imgPart["data"].([]byte), pngBytes) {
		t.Fatal("resolved generated image bytes mismatch")
	}
}

func TestLocalImageResolutionWithBaseURLSubpath(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	t.Chdir(dir)

	repo, err := repository.Open("sqlite:///" + filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	cfg := &config.Config{
		BaseURL: "https://studio.example.com/chatgpt/",
		Image:   config.ImageSettings{RetentionDays: 30, Storage: config.ImageStorage{Mode: "local"}},
	}
	uploads := service.NewUploadServiceWithRoot(cfg, filepath.Join(dir, "uploads"))
	images := service.NewImageService(repo, cfg)
	pngBytes := testPNGBytes(t)

	uploaded, err := uploads.Save("owner-a", pngBytes)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := images.Save(context.Background(), pngBytes, cfg.BaseURL)
	if err != nil {
		t.Fatal(err)
	}

	resolver := newLocalImageResolver(uploads, images, cfg)
	newCtx := func(ownerID string) *gin.Context {
		req := httptest.NewRequest(http.MethodPost, "/api/tasks/image-edit", nil)
		req.Host = "localhost:3000"
		c := testContext(req)
		if ownerID != "" {
			c.Set("identity", service.Identity{ID: ownerID, Role: "user"})
		}
		return c
	}

	// Absolute and relative URLs with /chatgpt prefix as well as root paths should all resolve locally
	validURLs := []string{
		"https://studio.example.com/chatgpt" + uploaded.URL,
		"/chatgpt" + uploaded.URL,
		uploaded.URL,
		"https://studio.example.com" + uploaded.URL,
		"https://studio.example.com/chatgpt/images/" + stored.Rel,
		"/chatgpt/images/" + stored.Rel,
		"/images/" + stored.Rel,
		"https://studio.example.com/images/" + stored.Rel,
	}
	for _, target := range validURLs {
		img, handled, err := resolver.resolve(newCtx("owner-a"), imageReference{Value: target})
		if !handled || err != nil || !bytes.Equal(img.Data, pngBytes) {
			t.Fatalf("resolve(%q) failed: handled=%v err=%v len=%d", target, handled, err, len(img.Data))
		}
	}

	// Sibling prefix must not be falsely stripped
	if _, handled, err := resolver.resolve(newCtx("owner-a"), imageReference{Value: "/chatgpt-other" + uploaded.URL}); !handled || err == nil {
		t.Fatalf("expected sibling prefix relative path to fail, handled=%v err=%v", handled, err)
	}

	// Cross-user access on prefixed upload URL must still be rejected
	if _, handled, err := resolver.resolve(newCtx("owner-b"), imageReference{Value: "https://studio.example.com/chatgpt" + uploaded.URL}); !handled || err == nil {
		t.Fatalf("expected cross-user prefixed upload URL to fail, handled=%v err=%v", handled, err)
	}
}
