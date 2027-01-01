package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestLocalImagesExcludesThumbnails(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "2026", "08", "10")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"manual.webp", "manual_thumbnail.png", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	service := &ImageService{root: root}
	items, err := service.localImages()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].rel != "2026/08/10/manual.webp" {
		t.Fatalf("unexpected local images: %#v", items)
	}
}

func TestCleanupExpiredRemovesWebDAVImages(t *testing.T) {
	var deletedPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletedPath = r.URL.Path
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
	}))
	defer server.Close()

	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	old := time.Now().AddDate(0, 0, -2).Format("2006-01-02 15:04:05")
	item := repository.File{
		Path: "2020/01/01/expired.png", Kind: "image", Name: "expired.png",
		Date: "2020-01-01", Size: 1, ContentType: "image/png",
		Storage: "webdav", WebDAV: true, CreatedAt: old,
	}
	if err := repo.SaveFile(context.Background(), item); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{Image: config.ImageSettings{
		RetentionDays: 1,
		Storage:       config.ImageStorage{WebDAVURL: server.URL, WebDAVRootPath: "images"},
	}}
	service := &ImageService{repo: repo, config: cfg, root: t.TempDir()}
	if err := service.CleanupExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if deletedPath != "/images/2020/01/01/expired.png" {
		t.Fatalf("WebDAV DELETE path = %q", deletedPath)
	}
	if _, err := repo.File(context.Background(), item.Path); err != repository.ErrNotFound {
		t.Fatalf("expired image still indexed: err = %v", err)
	}
}

func TestCleanupExpiredContinuesOnSingleWebDAVError(t *testing.T) {
	deleted := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/images/2020/01/01/fail.png" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		deleted[r.URL.Path] = true
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	old := time.Now().AddDate(0, 0, -2).Format("2006-01-02 15:04:05")
	fresh := time.Now().Format("2006-01-02 15:04:05")
	for _, item := range []repository.File{
		{Path: "2020/01/01/fail.png", Kind: "image", Name: "fail.png", Date: "2020-01-01", Size: 1, ContentType: "image/png", Storage: "webdav", WebDAV: true, CreatedAt: old},
		{Path: "2020/01/02/ok.png", Kind: "image", Name: "ok.png", Date: "2020-01-02", Size: 1, ContentType: "image/png", Storage: "webdav", WebDAV: true, CreatedAt: old},
		{Path: "2026/12/19/keep.png", Kind: "image", Name: "keep.png", Date: "2026-12-19", Size: 1, ContentType: "image/png", Storage: "webdav", WebDAV: true, CreatedAt: fresh},
	} {
		if err := repo.SaveFile(context.Background(), item); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &config.Config{Image: config.ImageSettings{
		RetentionDays: 1,
		Storage:       config.ImageStorage{WebDAVURL: server.URL, WebDAVRootPath: "images"},
	}}
	service := &ImageService{repo: repo, config: cfg, root: t.TempDir()}
	if err := service.CleanupExpired(context.Background()); err == nil {
		t.Fatal("expected error for failed WebDAV deletion")
	}
	if !deleted["/images/2020/01/02/ok.png"] || len(deleted) != 1 {
		t.Fatalf("expected only second expired image deleted despite first failure, got %#v", deleted)
	}
	if _, err := repo.File(context.Background(), "2020/01/02/ok.png"); err != repository.ErrNotFound {
		t.Fatalf("expected second expired image removed from index, got %v", err)
	}
	if _, err := repo.File(context.Background(), "2026/12/19/keep.png"); err != nil {
		t.Fatalf("expected fresh image preserved, got %v", err)
	}
}

func makeValidPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.Set(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestImageSavePersistsPromptAndSearch(t *testing.T) {
	ctx := context.Background()
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "prompt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	cfg := &config.Config{Image: config.ImageSettings{Storage: config.ImageStorage{Mode: "local"}}}
	svc := &ImageService{repo: repo, config: cfg, root: t.TempDir()}

	first, err := svc.Save(ctx, makeValidPNG(t, 10, 20, 30), "http://localhost:8000", "  Cyberpunk Neon Tokyo Street  ")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Save(ctx, makeValidPNG(t, 40, 50, 60), "http://localhost:8000", "一只戴墨镜的橘猫在海边冲浪")
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := svc.Save(ctx, makeValidPNG(t, 70, 80, 90), "http://localhost:8000")
	if err != nil {
		t.Fatal(err)
	}

	items, err := svc.List(ctx, "http://localhost:8000", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}
	byRel := map[string]map[string]any{}
	for _, item := range items {
		byRel[item["rel"].(string)] = item
	}
	if got := byRel[first.Rel]["prompt"]; got != "Cyberpunk Neon Tokyo Street" {
		t.Fatalf("first prompt = %q, want trimmed prompt", got)
	}
	if got := byRel[second.Rel]["prompt"]; got != "一只戴墨镜的橘猫在海边冲浪" {
		t.Fatalf("second prompt = %q", got)
	}
	if got := byRel[legacy.Rel]["prompt"]; got != "" {
		t.Fatalf("legacy prompt = %q, want empty", got)
	}

	// 按提示词搜索（不区分大小写）
	neonItems, err := svc.List(ctx, "http://localhost:8000", "neon tokyo", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(neonItems) != 1 || neonItems[0]["rel"] != first.Rel {
		t.Fatalf("expected prompt search to match first image, got %#v", neonItems)
	}

	// 按中文提示词搜索
	catItems, err := svc.List(ctx, "http://localhost:8000", "橘猫", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(catItems) != 1 || catItems[0]["rel"] != second.Rel {
		t.Fatalf("expected Chinese prompt search to match second image, got %#v", catItems)
	}

	// 按文件名搜索（不区分大小写）
	legacyName := filepath.Base(legacy.Rel)
	nameItems, err := svc.List(ctx, "http://localhost:8000", strings.ToUpper(legacyName[:8]), "", "")
	if err != nil {
		t.Fatal(err)
	}
	foundLegacy := false
	for _, item := range nameItems {
		if item["rel"] == legacy.Rel {
			foundLegacy = true
		}
	}
	if !foundLegacy {
		t.Fatalf("expected filename search to include legacy image %q, got %#v", legacy.Rel, nameItems)
	}
}

func TestImageListAndSyncPreservePrompt(t *testing.T) {
	ctx := context.Background()
	var uploadedPaths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "MKCOL":
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			uploadedPaths = append(uploadedPaths, r.URL.Path)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	cfg := &config.Config{Image: config.ImageSettings{
		Storage: config.ImageStorage{
			Enabled:        false,
			Mode:           "local",
			WebDAVURL:      server.URL,
			WebDAVRootPath: "images",
		},
	}}
	svc := &ImageService{repo: repo, config: cfg, root: t.TempDir()}

	wantPrompt := "极简建筑摄影，晨光洒在白色混凝土阶梯上"
	stored, err := svc.Save(ctx, makeValidPNG(t, 120, 130, 140), "http://localhost:8000", wantPrompt)
	if err != nil {
		t.Fatal(err)
	}

	// 开启 WebDAV 后执行 Sync，验证 Prompt 不会被覆盖为空
	cfg.Image.Storage.Enabled = true
	cfg.Image.Storage.Mode = "both"
	summary, err := svc.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if summary["uploaded"] != 1 || len(uploadedPaths) != 1 {
		t.Fatalf("unexpected sync summary=%#v uploaded=%#v", summary, uploadedPaths)
	}
	rec, err := repo.File(ctx, stored.Rel)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.WebDAV || rec.Storage != "both" || rec.Prompt != wantPrompt {
		t.Fatalf("after Sync expected WebDAV=true Storage=both Prompt=%q, got %+v", wantPrompt, rec)
	}

	// 移除本地文件后再调用 List（触发 Local=false, Storage=webdav 回写 SaveFile），验证 Prompt 仍保留
	localPath, err := svc.LocalPath(stored.Rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(localPath); err != nil {
		t.Fatal(err)
	}
	items, err := svc.List(ctx, "http://localhost:8000", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0]["storage"] != "webdav" || items[0]["prompt"] != wantPrompt {
		t.Fatalf("after List state transition expected storage=webdav prompt=%q, got %#v", wantPrompt, items)
	}
}

func TestDeletingConversationPreservesGalleryPrompt(t *testing.T) {
	ctx := context.Background()
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "conv.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	cfg := &config.Config{Image: config.ImageSettings{Storage: config.ImageStorage{Mode: "local"}}}
	images := &ImageService{repo: repo, config: cfg, root: t.TempDir()}
	convs := NewConversationService(repo)

	prompt := "雨夜复古电车驶过霓虹街道"
	stored, err := images.Save(ctx, makeValidPNG(t, 200, 100, 50), "http://localhost:8000", prompt)
	if err != nil {
		t.Fatal(err)
	}

	conv, err := convs.Create(ctx, repository.Conversation{
		OwnerID: "admin",
		Title:   prompt,
		Type:    "image",
		Model:   "gpt-image-2.6",
		Messages: []map[string]any{
			{"role": "user", "content": prompt},
			{"role": "assistant", "content": []map[string]any{{"type": "image_task", "url": stored.URL}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	removed, err := convs.Delete(ctx, "admin", conv.ID)
	if err != nil || !removed {
		t.Fatalf("delete conversation failed: removed=%v err=%v", removed, err)
	}
	if _, err := convs.Clear(ctx, "admin", ""); err != nil {
		t.Fatal(err)
	}

	items, err := images.List(ctx, "http://localhost:8000", "复古电车", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0]["rel"] != stored.Rel || items[0]["prompt"] != prompt {
		t.Fatalf("expected gallery image and prompt preserved after conversation deletion, got %#v", items)
	}
}

func TestSQLiteMigrationAddsPromptColumnToLegacyFilesTable(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := gorm.Open(sqlite.Open(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	// 构造不含 prompt 字段的老表并插入一条已有记录
	createSQL := `CREATE TABLE files (
		id integer PRIMARY KEY AUTOINCREMENT,
		path text NOT NULL,
		kind text NOT NULL,
		name text NOT NULL,
		date text NOT NULL,
		size integer NOT NULL,
		content_type text NOT NULL,
		storage text NOT NULL,
		local numeric NOT NULL,
		web_dav numeric NOT NULL,
		remote_url text NOT NULL,
		width integer,
		height integer,
		created_at text NOT NULL
	);`
	if err := rawDB.Exec(createSQL).Error; err != nil {
		t.Fatal(err)
	}
	insertSQL := `INSERT INTO files (path, kind, name, date, size, content_type, storage, local, web_dav, remote_url, created_at)
		VALUES ('2026/01/01/old.png', 'image', 'old.png', '2026-01-01', 10, 'image/png', 'local', 1, 0, '', '2026-01-01 00:00:00');`
	if err := rawDB.Exec(insertSQL).Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, err := rawDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}

	repo, err := repository.Open("sqlite:///" + dbPath)
	if err != nil {
		t.Fatalf("repository.Open failed on legacy files table: %v", err)
	}
	defer repo.Close()

	oldItem, err := repo.File(context.Background(), "2026/01/01/old.png")
	if err != nil {
		t.Fatal(err)
	}
	if oldItem.Prompt != "" {
		t.Fatalf("legacy row prompt = %q, want empty", oldItem.Prompt)
	}

	newItem := repository.File{
		Path: "2026/12/19/new.png", Kind: "image", Name: "new.png", Date: "2026-12-19",
		Size: 12, ContentType: "image/png", Storage: "local", Local: true,
		Prompt: "migrated prompt", CreatedAt: "2026-12-19 10:00:00",
	}
	if err := repo.SaveFile(context.Background(), newItem); err != nil {
		t.Fatal(err)
	}
	got, err := repo.File(context.Background(), newItem.Path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Prompt != "migrated prompt" {
		t.Fatalf("new row prompt = %q, want %q", got.Prompt, "migrated prompt")
	}
}

func TestAIServiceGenerateImagePersistsPrompt(t *testing.T) {
	ctx := context.Background()
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "ai_prompt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	cfg := &config.Config{
		DefaultModel:   "gpt-5.3",
		ImageModelName: "gpt-image-2.6",
		Image: config.ImageSettings{
			StripMetadata:       true,
			AccountConcurrency:  4,
			AccountRetries:      1,
			PollTimeoutSeconds:  2,
			PollIntervalSeconds: 0.05,
			Storage:             config.ImageStorage{Mode: "local"},
		},
	}
	proxy := NewProxyService(cfg)
	tok := makeJWT("img-prompt@example.test", "plus", "client-test", time.Now().Add(48*time.Hour))
	clean := makeValidPNG(t, 77, 88, 99)
	stub := &multiAccountWebStub{behaviorByTok: map[string]string{tok: "ok"}, fixture: append(bytes.Clone(clean), []byte("trailing metadata")...)}
	proxy.tlsClient["|300"] = stub
	proxy.tlsClient["|180"] = stub

	accounts := NewAccountService(repo, proxy)
	if _, _, _, _, err := accounts.Add(ctx, []repository.Account{{AccessToken: tok}}); err != nil {
		t.Fatal(err)
	}
	images := &ImageService{repo: repo, config: cfg, root: t.TempDir()}
	logs := NewLogService(repo)
	ai := NewAIService(accounts, nil, images, logs, proxy, cfg)

	wantPrompt := "水彩风格的雪山湖畔木屋，黄昏暖光"
	callLog := logs.NewCallLog(Identity{ID: "admin", Role: "admin", Routes: []string{"web"}}, "/v1/images/generations", "gpt-image-2.6", "POST ", wantPrompt, time.Now())
	results, err := ai.Images(ctx, ImageRequest{
		Prompt:  wantPrompt,
		Model:   "gpt-image-2.6",
		Count:   1,
		Size:    "1024x1024",
		BaseURL: "http://localhost:8000",
	}, callLog)
	if err != nil {
		t.Fatalf("ai.Images failed: %v", err)
	}
	if len(results) != 1 || results[0].URL == "" {
		t.Fatalf("unexpected results: %#v", results)
	}
	b64, err := base64.StdEncoding.DecodeString(results[0].B64)
	if err != nil || !bytes.Equal(b64, clean) || results[0].Size != int64(len(clean)) ||
		results[0].Extension != ".png" || results[0].ContentType != "image/png" {
		t.Fatalf("image result does not match sanitized PNG: %v", err)
	}
	if results[0].width != 2 || results[0].height != 2 {
		t.Fatalf("unexpected dimensions passed to image usage: %dx%d", results[0].width, results[0].height)
	}

	items, err := images.List(ctx, "http://localhost:8000", "雪山湖畔", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0]["prompt"] != wantPrompt {
		t.Fatalf("expected generated image prompt %q in gallery, got %#v", wantPrompt, items)
	}
	local, err := images.Bytes(ctx, items[0]["path"].(string))
	if err != nil || !bytes.Equal(local, b64) || items[0]["size"] != results[0].Size {
		t.Fatalf("Base64, local file and database size differ: %v", err)
	}
}

func TestImageSaveMetadataModesAndWebDAV(t *testing.T) {
	ctx := context.Background()
	input, err := os.ReadFile(filepath.Join("..", "upstream", "testdata", "vp8x_no_alpha.webp"))
	if err != nil {
		t.Fatal(err)
	}
	type upload struct {
		body []byte
		mime string
	}
	uploads := make(chan upload, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "MKCOL":
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			uploads <- upload{body, r.Header.Get("Content-Type")}
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "images.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	cfg := &config.Config{Image: config.ImageSettings{Storage: config.ImageStorage{
		Enabled: true, Mode: "both", WebDAVURL: server.URL, WebDAVRootPath: "images",
	}}}
	images := &ImageService{repo: repo, config: cfg, root: t.TempDir()}
	for _, strip := range []bool{true, false} {
		cfg.Image.StripMetadata = strip
		stored, err := images.Save(ctx, input, "http://localhost")
		if err != nil {
			t.Fatal(err)
		}
		var remote upload
		select {
		case remote = <-uploads:
		default:
			t.Fatal("missing WebDAV upload")
		}
		wantSize := int64(len(input))
		if strip {
			wantSize = 110
		}
		local, err := images.Bytes(ctx, stored.Rel)
		if err != nil || stored.Extension != ".webp" || stored.ContentType != "image/webp" || remote.mime != stored.ContentType ||
			stored.Size != wantSize || int64(len(local)) != wantSize || !bytes.Equal(local, remote.body) || !bytes.Equal(local, stored.cleanData) {
			t.Fatalf("inconsistent local and WebDAV image for strip_metadata=%t: size=%d upload_mime=%q err=%v", strip, stored.Size, remote.mime, err)
		}
		if !strip && !bytes.Equal(local, input) {
			t.Fatal("disabled metadata stripping changed original bytes")
		}
		item, err := repo.File(ctx, stored.Rel)
		if err != nil || item.Size != wantSize || item.ContentType != "image/webp" ||
			item.Width == nil || *item.Width != 64 || item.Height == nil || *item.Height != 48 {
			t.Fatalf("unexpected indexed WebP: %+v, %v", item, err)
		}
	}
}

func TestImageServiceHandlesNullAndEmptyPromptAcrossSaveListSync(t *testing.T) {
	ctx := context.Background()
	var uploaded []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "MKCOL":
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			uploaded = append(uploaded, r.URL.Path)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	dbPath := filepath.Join(t.TempDir(), "null_prompt.db")
	repo, err := repository.Open("sqlite:///" + dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	root := t.TempDir()
	cfg := &config.Config{Image: config.ImageSettings{
		Storage: config.ImageStorage{
			Enabled:        false,
			Mode:           "local",
			WebDAVURL:      server.URL,
			WebDAVRootPath: "images",
		},
	}}
	svc := &ImageService{repo: repo, config: cfg, root: root}

	// 1. Save with empty prompt succeeds
	savedEmpty, err := svc.Save(ctx, makeValidPNG(t, 11, 22, 33), "http://localhost:8000", "")
	if err != nil {
		t.Fatalf("Save with empty prompt failed: %v", err)
	}

	// 2. Simulate an existing row with prompt IS NULL (as produced by nullable ALTER TABLE ADD COLUMN in SQLite/MySQL/PostgreSQL)
	nullRel := "2026/12/19/null_prompt.png"
	nullLocalPath := filepath.Join(root, filepath.FromSlash(nullRel))
	if err := os.MkdirAll(filepath.Dir(nullLocalPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nullLocalPath, makeValidPNG(t, 44, 55, 66), 0644); err != nil {
		t.Fatal(err)
	}
	rawDB, err := gorm.Open(sqlite.Open(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	rawSQLDB, err := rawDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer rawSQLDB.Close()
	if err := rawDB.Exec(
		`INSERT INTO files (path, kind, name, date, size, content_type, storage, local, web_dav, remote_url, prompt, created_at)
		 VALUES (?, 'image', 'null_prompt.png', '2026-12-19', 64, 'image/png', 'local', 1, 0, '', NULL, '2026-12-19 12:00:00')`,
		nullRel,
	).Error; err != nil {
		t.Fatalf("insert NULL prompt row failed: %v", err)
	}

	// 3. List & search work cleanly on both NULL and empty prompt rows
	items, err := svc.List(ctx, "http://localhost:8000", "", "", "")
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	for _, item := range items {
		if prompt, ok := item["prompt"].(string); !ok || prompt != "" {
			t.Fatalf("expected empty string prompt, got %#v", item["prompt"])
		}
	}
	matched, err := svc.List(ctx, "http://localhost:8000", "null_prompt", "", "")
	if err != nil || len(matched) != 1 || matched[0]["rel"] != nullRel {
		t.Fatalf("search by filename on NULL prompt row failed: matched=%#v err=%v", matched, err)
	}

	// 4. Sync with WebDAV works cleanly on both NULL and empty prompt rows
	cfg.Image.Storage.Enabled = true
	cfg.Image.Storage.Mode = "both"
	summary, err := svc.Sync(ctx)
	if err != nil {
		t.Fatalf("Sync failed: %v", err)
	}
	if summary["uploaded"] != 2 || summary["failed"] != 0 || len(uploaded) != 2 {
		t.Fatalf("unexpected sync summary=%#v uploaded=%#v", summary, uploaded)
	}
	for _, rel := range []string{savedEmpty.Rel, nullRel} {
		rec, err := repo.File(ctx, rel)
		if err != nil {
			t.Fatalf("repo.File(%q) failed: %v", rel, err)
		}
		if !rec.WebDAV || rec.Prompt != "" {
			t.Fatalf("unexpected synced record for %q: %+v", rel, rec)
		}
	}
}
