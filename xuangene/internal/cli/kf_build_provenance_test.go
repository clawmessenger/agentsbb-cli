package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestKfBuildDirtyInputs(t *testing.T) {
	cases := []struct {
		value     string
		want      int
		present   bool
		wantError bool
	}{
		{"", 0, false, false},   // 不是打包脚本产的：键不该出现
		{"0", 0, true, false},   // 干净
		{"3", 3, true, false},   // 脏
		{"abc", 0, false, true}, // 值域外：硬失败，不回落成 0
		{"-1", 0, false, true},
		{"1.5", 0, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			kfStubValue(t, &kfBuildDirtyInputs, tc.value)
			got, present, err := KfBuildDirtyInputs()
			if (err != nil) != tc.wantError {
				t.Fatalf("err = %v, wantError %v", err, tc.wantError)
			}
			if got != tc.want || present != tc.present {
				t.Fatalf("(%d, %v), want (%d, %v)", got, present, tc.want, tc.present)
			}
		})
	}
}

// 键不存在必须是「消失」，不是 null、也不是 0。
func TestKfVersionDocOmitsProvenanceWhenNotInjected(t *testing.T) {
	kfStubValue(t, &kfBuildDirtyInputs, "")

	doc, err := KfVersionDoc("v1.0.0", "abc123", "2026-12-01T00:00:00Z")
	if err != nil {
		t.Fatalf("KfVersionDoc = %v, want nil", err)
	}
	if doc["version"] != "v1.0.0" || doc["commit"] != "abc123" {
		t.Fatalf("doc = %v, version/commit were not preserved", doc)
	}
	if _, exists := doc["build_dirty_inputs"]; exists {
		t.Fatalf("doc = %v, build_dirty_inputs must be absent", doc)
	}
	body, _ := json.Marshal(doc)
	if strings.Contains(string(body), "build_dirty_inputs") {
		t.Fatalf("json = %s, key must not be serialized", body)
	}
}

func TestKfVersionDocIncludesProvenance(t *testing.T) {
	kfStubValue(t, &kfBuildDirtyInputs, "3")

	doc, err := KfVersionDoc("v1.0.0", "abc123", "x")
	if err != nil {
		t.Fatalf("KfVersionDoc = %v, want nil", err)
	}
	if doc["build_dirty_inputs"] != 3 {
		t.Fatalf("build_dirty_inputs = %#v, want int 3 (not a string)", doc["build_dirty_inputs"])
	}
}

// 值域外：构造文档就失败，不能带着 0 继续输出。
func TestKfVersionDocFailsOnInvalidProvenance(t *testing.T) {
	kfStubValue(t, &kfBuildDirtyInputs, "abc")

	doc, err := KfVersionDoc("v1.0.0", "abc123", "x")
	if err == nil {
		t.Fatal("KfVersionDoc = nil error, want a hard failure")
	}
	if doc != nil {
		t.Fatalf("doc = %v, want nil on error", doc)
	}
}
