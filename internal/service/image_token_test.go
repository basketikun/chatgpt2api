package service

import (
	"context"
	"errors"
	"path/filepath"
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
