package handler

import (
	"strings"
	"testing"
)

func TestNormalizeAccountRemark(t *testing.T) {
	value, err := normalizeAccountRemark("  主力号  ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if value == nil || *value != "主力号" {
		t.Fatalf("unexpected remark: %#v", value)
	}

	// 空串/纯空白 = 清空备注（写 NULL）
	for _, input := range []string{"", "   ", "\t\n"} {
		value, err := normalizeAccountRemark(input)
		if err != nil {
			t.Fatalf("unexpected error for %q: %v", input, err)
		}
		if value != nil {
			t.Fatalf("expected nil for %q, got %#v", input, value)
		}
	}

	// 超长按字符数拒绝（不是字节数）
	if _, err := normalizeAccountRemark(strings.Repeat("号", accountRemarkLimit+1)); err == nil {
		t.Fatal("expected error for too long remark")
	}
	if value, err := normalizeAccountRemark(strings.Repeat("号", accountRemarkLimit)); err != nil || value == nil || len([]rune(*value)) != accountRemarkLimit {
		t.Fatalf("limit boundary should pass: %v %#v", err, value)
	}
}

func TestNormalizeAccountGroupName(t *testing.T) {
	value, err := normalizeAccountGroupName(" 付费 ")
	if err != nil || value == nil || *value != "付费" {
		t.Fatalf("unexpected group name: %#v %v", value, err)
	}
	if value, err := normalizeAccountGroupName("   "); err != nil || value != nil {
		t.Fatalf("blank group should clear: %#v %v", value, err)
	}
	if _, err := normalizeAccountGroupName(strings.Repeat("组", accountGroupNameLimit+1)); err == nil {
		t.Fatal("expected error for too long group name")
	}
}
