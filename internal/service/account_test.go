package service

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

func TestImportedAccountKeepsExistingFields(t *testing.T) {
	payload, _ := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]any{"chatgpt_plan_type": "PLUS"}, "https://api.openai.com/profile": map[string]any{"email": "a@example.com"}})
	token := "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
	current := repository.Account{AccessToken: token, RefreshToken: "refresh", Proxy: "http://proxy", Quota: 12, Success: 3, Type: "free"}
	merged := mergeImportedAccount(current, repository.Account{AccessToken: token})
	if err := applyTokenClaims(&merged); err != nil {
		t.Fatal(err)
	}
	if merged.RefreshToken != "refresh" || merged.Proxy != "http://proxy" || merged.Quota != 12 || merged.Success != 3 || merged.Type != "plus" {
		t.Fatalf("unexpected merged account: %#v", merged)
	}
}

func TestMergeImportedAccountKeepsRemarkAndGroup(t *testing.T) {
	remark, group := "主力号", "付费"
	current := repository.Account{AccessToken: "token", Remark: &remark, GroupName: &group, Type: "free"}
	merged := mergeImportedAccount(current, repository.Account{AccessToken: "token"})
	if merged.Remark == nil || *merged.Remark != "主力号" {
		t.Fatalf("remark lost: %#v", merged.Remark)
	}
	if merged.GroupName == nil || *merged.GroupName != "付费" {
		t.Fatalf("group lost: %#v", merged.GroupName)
	}

	// 显式传入非空值时覆盖
	newRemark, newGroup := "备用号", "免费"
	merged = mergeImportedAccount(current, repository.Account{AccessToken: "token", Remark: &newRemark, GroupName: &newGroup})
	if *merged.Remark != "备用号" || *merged.GroupName != "免费" {
		t.Fatalf("explicit values not applied: %#v", merged)
	}

	// 传入空白字符串时保留旧值，避免重新导入把手工备注清空
	blank := "   "
	merged = mergeImportedAccount(current, repository.Account{AccessToken: "token", Remark: &blank, GroupName: &blank})
	if *merged.Remark != "主力号" || *merged.GroupName != "付费" {
		t.Fatalf("blank values should keep current: %#v", merged)
	}

	// 新账号导入空字段时保持为空（未分组、无备注）
	fresh := mergeImportedAccount(repository.Account{}, repository.Account{AccessToken: "token"})
	if fresh.Remark != nil || fresh.GroupName != nil {
		t.Fatalf("fresh account should stay empty: %#v", fresh)
	}
}
