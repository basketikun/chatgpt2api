package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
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
