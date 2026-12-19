package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	_ "golang.org/x/image/webp"
)

const MaxReferenceImageBytes = 10 << 20

var (
	ErrEmptyUpload       = errors.New("图片文件为空")
	ErrUploadTooLarge    = errors.New("图片大小不能超过 10MB")
	ErrInvalidImage      = errors.New("仅支持 PNG、JPEG、WebP、GIF 图片文件")
	ErrInvalidUploadName = errors.New("图片路径不合法")
)

type UploadService struct {
	config *config.Config
	root   string
}

type UploadedImage struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

func NewUploadService(cfg *config.Config) *UploadService {
	return &UploadService{config: cfg, root: filepath.Join("data", "uploads")}
}

func NewUploadServiceWithRoot(cfg *config.Config, root string) *UploadService {
	return &UploadService{config: cfg, root: root}
}

func (s *UploadService) Save(ownerID string, data []byte) (UploadedImage, error) {
	if ownerID == "" {
		return UploadedImage{}, ErrUnauthorized
	}
	if len(data) == 0 {
		return UploadedImage{}, ErrEmptyUpload
	}
	if len(data) > MaxReferenceImageBytes {
		return UploadedImage{}, ErrUploadTooLarge
	}
	ext, contentType, err := detectReferenceImage(data)
	if err != nil {
		return UploadedImage{}, err
	}
	sum := sha256.Sum256(data)
	name := hex.EncodeToString(sum[:]) + ext
	dir := filepath.Join(s.root, uploadOwnerDir(ownerID))
	if err := os.MkdirAll(dir, 0755); err != nil {
		return UploadedImage{}, err
	}
	target := filepath.Join(dir, name)
	now := time.Now()
	if info, err := os.Stat(target); err == nil && !info.IsDir() {
		_ = os.Chtimes(target, now, now)
		return UploadedImage{Name: name, URL: "/api/uploads/" + name, ContentType: contentType, Size: int64(len(data))}, nil
	}
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return UploadedImage{}, err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return UploadedImage{}, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return UploadedImage{}, err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		os.Remove(tmpPath)
		if info, statErr := os.Stat(target); statErr != nil || info.IsDir() {
			return UploadedImage{}, err
		}
		_ = os.Chtimes(target, now, now)
	}
	return UploadedImage{Name: name, URL: "/api/uploads/" + name, ContentType: contentType, Size: int64(len(data))}, nil
}

func (s *UploadService) Path(ownerID string, name string) (string, string, error) {
	if ownerID == "" {
		return "", "", ErrUnauthorized
	}
	contentType, err := validateUploadName(name)
	if err != nil {
		return "", "", err
	}
	ownerRoot, err := filepath.Abs(filepath.Join(s.root, uploadOwnerDir(ownerID)))
	if err != nil {
		return "", "", repository.ErrNotFound
	}
	target, err := filepath.Abs(filepath.Join(ownerRoot, name))
	if err != nil || !strings.HasPrefix(target, ownerRoot+string(os.PathSeparator)) {
		return "", "", ErrInvalidUploadName
	}
	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		return "", "", repository.ErrNotFound
	}
	return target, contentType, nil
}

func (s *UploadService) Read(ownerID string, name string) ([]byte, string, error) {
	path, contentType, err := s.Path(ownerID, name)
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", repository.ErrNotFound
		}
		return nil, "", err
	}
	return data, contentType, nil
}

func (s *UploadService) CleanupExpired(ctx context.Context) error {
	if s.config == nil || s.config.Image.RetentionDays <= 0 {
		return nil
	}
	if err := os.MkdirAll(s.root, 0755); err != nil {
		return err
	}
	cutoffTime := time.Now().Add(-time.Duration(s.config.Image.RetentionDays) * 24 * time.Hour)
	var errs []error
	err := filepath.Walk(s.root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			errs = append(errs, walkErr)
			return nil
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if !info.IsDir() && info.ModTime().Before(cutoffTime) {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
		return nil
	})
	if err != nil {
		errs = append(errs, err)
	}
	s.cleanupEmptyDirs()
	return errors.Join(errs...)
}

func (s *UploadService) cleanupEmptyDirs() {
	dirs := []string{}
	_ = filepath.Walk(s.root, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.IsDir() && path != s.root {
			dirs = append(dirs, path)
		}
		return nil
	})
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, dir := range dirs {
		_ = os.Remove(dir)
	}
}

func uploadOwnerDir(ownerID string) string {
	sum := sha256.Sum256([]byte(ownerID))
	return hex.EncodeToString(sum[:16])
}

func detectReferenceImage(data []byte) (string, string, error) {
	detected := http.DetectContentType(data)
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return "", "", ErrInvalidImage
	}
	switch format {
	case "png":
		if detected != "image/png" {
			return "", "", ErrInvalidImage
		}
		return ".png", "image/png", nil
	case "jpeg":
		if detected != "image/jpeg" {
			return "", "", ErrInvalidImage
		}
		return ".jpg", "image/jpeg", nil
	case "webp":
		if detected != "image/webp" {
			return "", "", ErrInvalidImage
		}
		return ".webp", "image/webp", nil
	case "gif":
		if detected != "image/gif" {
			return "", "", ErrInvalidImage
		}
		return ".gif", "image/gif", nil
	default:
		return "", "", ErrInvalidImage
	}
}

func validateUploadName(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, `/\`) {
		return "", ErrInvalidUploadName
	}
	dot := strings.IndexByte(name, '.')
	if dot != 64 || strings.LastIndexByte(name, '.') != dot {
		return "", ErrInvalidUploadName
	}
	for i := 0; i < 64; i++ {
		ch := name[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return "", ErrInvalidUploadName
		}
	}
	switch name[64:] {
	case ".png":
		return "image/png", nil
	case ".jpg":
		return "image/jpeg", nil
	case ".webp":
		return "image/webp", nil
	case ".gif":
		return "image/gif", nil
	default:
		return "", ErrInvalidUploadName
	}
}
