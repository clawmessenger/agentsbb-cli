package auth

import "testing"

// kf: 官方临时黑名单的可插拔数据源（三期·用户停用）。注册后 Is* 命中动态
// lookup；传 nil 恢复默认（仅内置紧急名单），语义与历史行为逐字节等价。
func TestSetDisabledUserLookups(t *testing.T) {
	defer SetDisabledUserLookups(nil, nil) // 测试后清理，不污染其他用例

	if IsTemporarilyDisabledUserID("kf-not-registered") {
		t.Fatal("unregistered id must not be disabled before lookups are set")
	}

	SetDisabledUserLookups(
		func(id string) bool { return id == "kf-disabled-id" },
		func(email string) bool { return email == "kf-disabled@test" },
	)

	if !IsTemporarilyDisabledUserID("kf-disabled-id") {
		t.Error("custom lookup id must be honored")
	}
	if !IsTemporarilyDisabledUserEmail("KF-DISABLED@TEST") {
		t.Error("custom lookup email must be honored (case-insensitive)")
	}
	if IsTemporarilyDisabledUserID("kf-other") {
		t.Error("non-matching id must stay enabled")
	}

	// 内置紧急名单仍在生效（官方语义保留）
	SetDisabledUserLookups(nil, nil)
	if !IsTemporarilyDisabledUserID("514492f7-b30f-4147-bd33-c0e8ce5d6d4f") {
		t.Error("built-in denylist must keep working after lookups are cleared")
	}
}
