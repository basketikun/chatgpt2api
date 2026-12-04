package repository

import (
	"context"
	"path/filepath"
	"testing"
)

func TestImageAccountAvailable(t *testing.T) {
	repo, err := Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	ctx := context.Background()
	email := "a@example.com"
	account := Account{AccessToken: "token", Email: &email, AccountID: "acc", Type: "free", Status: "正常", Quota: 5, CreatedAt: "2026-11-22T00:00:00Z"}
	if _, _, err := repo.SaveAccounts(ctx, []Account{account}); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name      string
		routes    []string
		plans     []string
		attempted map[string]bool
		want      bool
	}{
		{"available", []string{"web"}, nil, nil, true},
		{"attempted", []string{"web"}, nil, map[string]bool{email: true}, false},
		{"codex route needs codex account", []string{"codex"}, nil, nil, false},
		{"plan mismatch", []string{"web"}, []string{"plus"}, nil, false},
	} {
		available, err := repo.ImageAccountAvailable(ctx, test.routes, test.plans, test.attempted)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if available != test.want {
			t.Errorf("%s: available = %v, want %v", test.name, available, test.want)
		}
	}

	if _, err := repo.UpdateAccount(ctx, email, map[string]any{"quota": 0}); err != nil {
		t.Fatal(err)
	}
	if available, err := repo.ImageAccountAvailable(ctx, []string{"web"}, nil, nil); err != nil || available {
		t.Fatalf("quota exhausted: available = %v, err = %v", available, err)
	}
}

func openTestRepo(t *testing.T) (*Repository, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	repo, err := Open("sqlite:///" + path)
	if err != nil {
		t.Fatalf("open repository: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	return repo, path
}

func strPtr(value string) *string { return &value }

func TestMigrateAddsRemarkAndGroupColumnsToExistingDatabase(t *testing.T) {
	repo, path := openTestRepo(t)
	// 模拟旧版本数据库：先删掉分组索引，再删除新列，然后重新打开触发迁移。
	if err := repo.db.Exec("DROP INDEX IF EXISTS idx_accounts_group_name").Error; err != nil {
		t.Fatalf("drop index: %v", err)
	}
	if err := repo.db.Exec("ALTER TABLE accounts DROP COLUMN group_name").Error; err != nil {
		t.Fatalf("drop group_name: %v", err)
	}
	if err := repo.db.Exec("ALTER TABLE accounts DROP COLUMN remark").Error; err != nil {
		t.Fatalf("drop remark: %v", err)
	}
	_ = repo.Close()

	// 连开两次，验证迁移幂等（第二次不应报错）。
	for i := 0; i < 2; i++ {
		reopened, err := Open("sqlite:///" + path)
		if err != nil {
			t.Fatalf("reopen #%d: %v", i+1, err)
		}
		if !reopened.db.Migrator().HasColumn(&Account{}, "remark") {
			t.Fatalf("reopen #%d: remark column missing", i+1)
		}
		if !reopened.db.Migrator().HasColumn(&Account{}, "group_name") {
			t.Fatalf("reopen #%d: group_name column missing", i+1)
		}
		if !reopened.db.Migrator().HasIndex(&Account{}, "idx_accounts_group_name") {
			t.Fatalf("reopen #%d: group_name index missing", i+1)
		}
		_ = reopened.Close()
	}
}

func TestNewDatabaseHasRemarkAndGroupIndex(t *testing.T) {
	repo, _ := openTestRepo(t)
	if !repo.db.Migrator().HasIndex(&Account{}, "idx_accounts_group_name") {
		t.Fatal("expected index on group_name for a fresh database")
	}
}

func TestAccountPageFiltersByRemarkQueryAndGroup(t *testing.T) {
	repo, _ := openTestRepo(t)
	ctx := context.Background()
	items := []Account{
		{AccessToken: "token-1", Email: strPtr("a@example.com"), Remark: strPtr("主力号"), GroupName: strPtr("付费"), AccountID: "1", Status: "正常"},
		{AccessToken: "token-2", Email: strPtr("b@example.com"), Remark: strPtr("备用号"), GroupName: strPtr("免费"), AccountID: "2", Status: "正常"},
		{AccessToken: "token-3", Email: strPtr("c@example.com"), AccountID: "3", Status: "正常"},
		{AccessToken: "token-4", Email: strPtr("d@example.com"), AccountID: "4", Status: "禁用"},
	}
	if _, _, err := repo.SaveAccounts(ctx, items); err != nil {
		t.Fatalf("save accounts: %v", err)
	}

	// 备注参与搜索
	found, _, _, _, err := repo.AccountPage(ctx, 1, 10, "主力", "", "", "")
	if err != nil {
		t.Fatalf("query by remark: %v", err)
	}
	if len(found) != 1 || found[0].Email == nil || *found[0].Email != "a@example.com" {
		t.Fatalf("unexpected remark search result: %+v", found)
	}

	// 分组精确筛选
	found, _, _, _, err = repo.AccountPage(ctx, 1, 10, "", "", "", "免费")
	if err != nil {
		t.Fatalf("filter by group: %v", err)
	}
	if len(found) != 1 || *found[0].Email != "b@example.com" {
		t.Fatalf("unexpected group filter result: %+v", found)
	}

	// 未分组筛选
	found, _, _, _, err = repo.AccountPage(ctx, 1, 10, "", "", "", UngroupedGroupFilter)
	if err != nil {
		t.Fatalf("filter ungrouped: %v", err)
	}
	if len(found) != 2 {
		t.Fatalf("unexpected ungrouped result: %+v", found)
	}

	// 未分组 + 状态组合：括号缺失会把 status 条件 OR 掉，这里必须只剩 c
	found, _, _, _, err = repo.AccountPage(ctx, 1, 10, "", "", "正常", UngroupedGroupFilter)
	if err != nil {
		t.Fatalf("filter ungrouped+status: %v", err)
	}
	if len(found) != 1 || *found[0].Email != "c@example.com" {
		t.Fatalf("ungrouped+status combination leaked: %+v", found)
	}

	// 备注搜索 + 状态组合：同样校验 OR 括号
	found, _, _, _, err = repo.AccountPage(ctx, 1, 10, "example.com", "", "禁用", "")
	if err != nil {
		t.Fatalf("query+status: %v", err)
	}
	if len(found) != 1 || *found[0].Email != "d@example.com" {
		t.Fatalf("query+status combination leaked: %+v", found)
	}

	// 分组去重列表（全局，不受当前页筛选影响）
	_, _, _, groups, err := repo.AccountPage(ctx, 1, 10, "主力", "", "", "")
	if err != nil {
		t.Fatalf("groups: %v", err)
	}
	if len(groups) != 2 {
		t.Fatalf("unexpected groups: %+v", groups)
	}
	seen := map[string]bool{groups[0]: true, groups[1]: true}
	if !seen["免费"] || !seen["付费"] {
		t.Fatalf("unexpected groups: %+v", groups)
	}
}

