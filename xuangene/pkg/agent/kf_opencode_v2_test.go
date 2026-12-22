package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestKfOpencodeUsesV2Contract(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"2.0.16", true},
		{"opencode 2.0.10", true},
		{"v2.0.28", true},
		{"2.1", true},
		{"1.17.7", false},
		{"opencode 1.17.7", false},
		{"v1.17.7-7-gabc1234", false},
		{"", false},
		{"garbage", false},
		{"not-a-version", false},
	}
	for _, tc := range cases {
		if got := opencodeUsesV2Contract(tc.version); got != tc.want {
			t.Errorf("opencodeUsesV2Contract(%q) = %v, want %v", tc.version, got, tc.want)
		}
	}
}

func TestKfOpencodeModelArg(t *testing.T) {
	cases := []struct {
		name          string
		model         string
		thinkingLevel string
		wantModel     string
		wantVariant   bool
	}{
		{"档位折叠进 model 串", "provider/model", "high", "provider/model#high", true},
		{"无档位不动 model", "provider/model", "", "provider/model", false},
		{"model 为空不折叠", "", "high", "", false},
		{"已有 # 档位被覆盖", "provider/model#low", "high", "provider/model#high", true},
		{"已有 # 档位无新档位保持", "provider/model#low", "", "provider/model#low", false},
	}
	for _, tc := range cases {
		gotModel, gotVariant := opencodeModelArg(tc.model, tc.thinkingLevel)
		if gotModel != tc.wantModel || gotVariant != tc.wantVariant {
			t.Errorf("%s: opencodeModelArg(%q, %q) = (%q, %v), want (%q, %v)",
				tc.name, tc.model, tc.thinkingLevel, gotModel, gotVariant, tc.wantModel, tc.wantVariant)
		}
	}
}

func TestKfOpencodeCheckMCPSupport(t *testing.T) {
	if err := opencodeCheckMCPSupport(""); err != nil {
		t.Fatalf("empty mcp content should pass, got %v", err)
	}
	err := opencodeCheckMCPSupport(`{"mcp":{"x":{"type":"remote","url":"http://localhost"}}}`)
	if !errors.Is(err, ErrOpenCodeV2MCPUnsupported) {
		t.Fatalf("non-empty mcp content under v2 should be rejected, got %v", err)
	}
	// 错误信息须指明恢复路径（降级 1.x 或挪配置渠道）
	msg := err.Error()
	if !strings.Contains(msg, "1.") && !strings.Contains(msg, "1.x") {
		t.Errorf("error message missing downgrade path: %s", msg)
	}
}

func TestKfOpencodeUsesV2CachesPerExecPath(t *testing.T) {
	// 隔离：清掉可能存在的缓存 key，避免依赖测试顺序
	orig := opencodeDetectContractVersion
	t.Cleanup(func() { opencodeDetectContractVersion = orig })
	opencodeContractCache = sync.Map{}

	calls := 0
	opencodeDetectContractVersion = func(ctx context.Context, execPath string) (string, error) {
		calls++
		return "opencode 2.0.28", nil
	}
	if opencodeUsesV2(context.Background(), "fake-opencode-v2") {
		// 探测到 2.x → true
	} else {
		t.Fatal("v2.0.28 should be detected as v2 contract")
	}
	if calls != 1 {
		t.Fatalf("detect called %d times on first use, want 1", calls)
	}
	// 第二次走缓存，不再探测
	opencodeUsesV2(context.Background(), "fake-opencode-v2")
	if calls != 1 {
		t.Fatalf("detect called %d times on second use, want cached (1)", calls)
	}
	// 不同 execPath 独立探测
	opencodeDetectContractVersion = func(ctx context.Context, execPath string) (string, error) {
		return "opencode 1.17.7", nil
	}
	if !opencodeUsesV2(context.Background(), "fake-opencode-v1") {
		// v1 → false（预期），只为确认探测发生
	}
	if v, ok := opencodeContractCache.Load("fake-opencode-v1"); !ok || v != false {
		t.Fatalf("v1 result should be cached as false, got %v (ok=%v)", v, ok)
	}
}

func TestKfOpencodeUsesV2DetectFailureAssumesV1(t *testing.T) {
	orig := opencodeDetectContractVersion
	t.Cleanup(func() { opencodeDetectContractVersion = orig })
	opencodeContractCache = sync.Map{}
	opencodeDetectContractVersion = func(ctx context.Context, execPath string) (string, error) {
		return "", errors.New("probe failed")
	}
	if opencodeUsesV2(context.Background(), "fake-opencode-broken") {
		t.Fatal("detect failure should assume v1 (false)")
	}
}
