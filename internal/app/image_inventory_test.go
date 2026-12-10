package app

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestInventoryChecksInstalledObjectsOnly(t *testing.T) {
	report := imageInventoryReport{
		Images: []imageInventoryRow{
			{Kind: "wish", ID: "present", State: "installed", ObjectKey: "wish-images/present", ObjectVersion: "private-digest"},
			{Kind: "whisper", ID: "converted", State: "installed", ObjectKey: "whisper-images/converted/original", ObjectVersion: "private-digest"},
			{Kind: "whisper", ID: "pending", State: "installed", ScanState: "pending", ObjectKey: "whisper-images/pending"},
			{Kind: "wish", ID: "upload", State: "uninstalled", UploadReserved: true},
			{Kind: "wish", ID: "cleanup", State: "cleanup"},
			{Kind: "wish", ID: "removed", State: "removed"},
			{Kind: "wish", ID: "invalid", State: "installed", ObjectKey: "other/invalid"},
			{Kind: "wish", ID: "variant", State: "installed", ObjectKey: "wish-images/variant/preview"},
		},
		States: map[string]int{}, ObjectChecks: map[string]int{},
	}
	calls := 0
	complete := checkInventoryObjects(context.Background(), &report, func(_ context.Context, key, version string) string {
		calls++
		if (key == "wish-images/present" || key == "whisper-images/converted/original") && version == "private-digest" {
			return "verified"
		}
		return "missing"
	})
	if complete || calls != 3 || report.ObjectChecks["verified"] != 2 || report.ObjectChecks["missing"] != 1 || report.ObjectChecks["not_applicable"] != 3 || report.ObjectChecks["invalid_metadata"] != 2 {
		t.Fatalf("对象分类错误：%+v，读取次数 %d", report.ObjectChecks, calls)
	}
	var output bytes.Buffer
	if err := json.NewEncoder(&output).Encode(report); err != nil || strings.Contains(output.String(), "-images/") || strings.Contains(output.String(), "private-digest") {
		t.Fatal("报告输出包含私有对象信息", err)
	}
}
