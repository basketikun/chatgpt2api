package service

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	buf := bytes.NewBuffer(nil)
	if err := png.Encode(buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	buf := bytes.NewBuffer(nil)
	if err := jpeg.Encode(buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestGIF(t *testing.T) []byte {
	t.Helper()
	img := image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White})
	buf := bytes.NewBuffer(nil)
	if err := gif.Encode(buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestUploadServiceSaveAndDedup(t *testing.T) {
	root := t.TempDir()
	svc := NewUploadServiceWithRoot(&config.Config{Image: config.ImageSettings{RetentionDays: 30}}, root)

	pngData := makeTestPNG(t)
	first, err := svc.Save("user-a", pngData)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first.URL, "/api/uploads/") || !strings.HasSuffix(first.Name, ".png") || first.ContentType != "image/png" || first.Size != int64(len(pngData)) {
		t.Fatalf("unexpected uploaded image: %#v", first)
	}

	path, _, err := svc.Path("user-a", first.Name)
	if err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	second, err := svc.Save("user-a", pngData)
	if err != nil {
		t.Fatal(err)
	}
	if second.URL != first.URL || second.Name != first.Name {
		t.Fatalf("expected deduplicated URL, got %#v vs %#v", first, second)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.ModTime().Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("expected re-upload to refresh modtime, got %v", info.ModTime())
	}

	for _, tc := range []struct {
		name string
		data []byte
		ext  string
		mime string
	}{
		{"jpeg", makeTestJPEG(t), ".jpg", "image/jpeg"},
		{"gif", makeTestGIF(t), ".gif", "image/gif"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uploaded, err := svc.Save("user-a", tc.data)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(uploaded.Name, tc.ext) || uploaded.ContentType != tc.mime {
				t.Fatalf("unexpected metadata: %#v", uploaded)
			}
		})
	}
}

func TestUploadServiceWebP(t *testing.T) {
	webpData, err := os.ReadFile(filepath.Join("..", "upstream", "testdata", "vp8x_alpha.webp"))
	if err != nil {
		t.Fatal(err)
	}
	svc := NewUploadServiceWithRoot(&config.Config{Image: config.ImageSettings{RetentionDays: 30}}, t.TempDir())
	uploaded, err := svc.Save("user-a", webpData)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(uploaded.Name, ".webp") || uploaded.ContentType != "image/webp" {
		t.Fatalf("unexpected webp upload: %#v", uploaded)
	}
}

func TestUploadServiceRejectsInvalidAndOversized(t *testing.T) {
	svc := NewUploadServiceWithRoot(&config.Config{Image: config.ImageSettings{RetentionDays: 30}}, t.TempDir())

	if _, err := svc.Save("user-a", nil); err != ErrEmptyUpload {
		t.Fatalf("expected ErrEmptyUpload, got %v", err)
	}
	if _, err := svc.Save("user-a", make([]byte, MaxReferenceImageBytes+1)); err != ErrUploadTooLarge {
		t.Fatalf("expected ErrUploadTooLarge, got %v", err)
	}
	for _, sample := range [][]byte{
		[]byte("hello world"),
		[]byte("<svg xmlns='http://www.w3.org/2000/svg'><script>alert(1)</script></svg>"),
		[]byte("\x89PNG\r\n\x1a\nnot-a-valid-png"),
	} {
		if _, err := svc.Save("user-a", sample); err != ErrInvalidImage {
			t.Fatalf("expected ErrInvalidImage for %q, got %v", sample, err)
		}
	}
}

func TestUploadServiceOwnerIsolationAndTraversal(t *testing.T) {
	svc := NewUploadServiceWithRoot(&config.Config{Image: config.ImageSettings{RetentionDays: 30}}, t.TempDir())
	pngData := makeTestPNG(t)

	uploaded, err := svc.Save("user-a", pngData)
	if err != nil {
		t.Fatal(err)
	}
	got, mimeType, err := svc.Read("user-a", uploaded.Name)
	if err != nil || mimeType != "image/png" || !bytes.Equal(got, pngData) {
		t.Fatalf("owner read failed: mime=%q err=%v", mimeType, err)
	}
	if _, _, err := svc.Read("user-b", uploaded.Name); err != repository.ErrNotFound {
		t.Fatalf("expected cross-user read to return ErrNotFound, got %v", err)
	}
	if _, _, err := svc.Read("", uploaded.Name); err != ErrUnauthorized {
		t.Fatalf("expected empty owner read to return ErrUnauthorized, got %v", err)
	}
	for _, bad := range []string{
		"",
		"../config.yaml",
		"..\\config.yaml",
		"sub/" + uploaded.Name,
		strings.ToUpper(uploaded.Name),
		strings.TrimSuffix(uploaded.Name, ".png") + ".svg",
		"not-a-sha256.png",
	} {
		if _, _, err := svc.Path("user-a", bad); err != ErrInvalidUploadName {
			t.Fatalf("expected ErrInvalidUploadName for %q, got %v", bad, err)
		}
	}
}

func TestUploadServiceCleanupExpired(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{Image: config.ImageSettings{RetentionDays: 7}}
	svc := NewUploadServiceWithRoot(cfg, root)

	oldUpload, err := svc.Save("user-a", makeTestPNG(t))
	if err != nil {
		t.Fatal(err)
	}
	freshUpload, err := svc.Save("user-b", makeTestJPEG(t))
	if err != nil {
		t.Fatal(err)
	}
	oldPath, _, err := svc.Path("user-a", oldUpload.Name)
	if err != nil {
		t.Fatal(err)
	}
	expired := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(oldPath, expired, expired); err != nil {
		t.Fatal(err)
	}

	if err := svc.CleanupExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Path("user-a", oldUpload.Name); err != repository.ErrNotFound {
		t.Fatalf("expected expired upload removed, got %v", err)
	}
	if _, err := os.Stat(filepath.Dir(oldPath)); !os.IsNotExist(err) {
		t.Fatalf("expected empty owner dir removed, stat err = %v", err)
	}
	if _, _, err := svc.Path("user-b", freshUpload.Name); err != nil {
		t.Fatalf("expected fresh upload kept, got %v", err)
	}
}
