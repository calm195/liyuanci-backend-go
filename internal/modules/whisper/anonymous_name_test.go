package whisper

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// TestPrepareAnonymousDirectory 验证并发首次启动可共享私有目录，重启保留既有清册。
func TestPrepareAnonymousDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "anonymous-codes")
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- prepareAnonymousDirectory(dir) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatalf("未创建私有目录：%v %v", info, err)
	}
	s := &Service{anonymousOccupancyDir: dir}
	if err := s.writeReservations(map[string]struct{}{"a3K7p2": {}}, ""); err != nil {
		t.Fatal(err)
	}
	if err := prepareAnonymousDirectory(dir); err != nil {
		t.Fatal(err)
	}
	if err := s.checkCodeReservation("a3K7p2"); err != nil {
		t.Fatalf("重启后占用清册不可用：%v", err)
	}
}

// TestRejectUnsafeAnonymousDirectory 验证异常路径不会被自动修复或覆盖。
func TestRejectUnsafeAnonymousDirectory(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(root, "shared")
	if err := os.Mkdir(shared, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0750); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, link, shared, filepath.Join(root, "missing", "child")} {
		if err := prepareAnonymousDirectory(path); !errors.Is(err, command.ErrUnavailable) {
			t.Errorf("未拒绝异常路径 %q：%v", path, err)
		}
	}
	if err := prepareAnonymousDirectory("relative"); !errors.Is(err, command.ErrInvalid) {
		t.Fatalf("未拒绝相对路径：%v", err)
	}
}

// TestAnonymousDirectoryNeedsLegacyProof 旧格式码值文件缺少独立校验时禁止重建归档。
func TestAnonymousDirectoryNeedsLegacyProof(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "anonymous-codes")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a3K7p2"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := prepareAnonymousDirectory(dir); err != nil {
		t.Fatal(err)
	}
	s := &Service{anonymousOccupancyDir: dir}
	if _, err := s.recoverLegacyReservations(0); !errors.Is(err, command.ErrUnavailable) {
		t.Fatalf("未拒绝缺少校验的历史清册：%v", err)
	}
}

// TestAnonymousArchiveUpgrade 非空旧归档只在独立摘要一致时升级，之后不能换回旧归档。
func TestAnonymousArchiveUpgrade(t *testing.T) {
	s := &Service{anonymousOccupancyDir: t.TempDir()}
	digest, data := reservationData(map[string]struct{}{"a3K7p2": {}})
	stale := digest + "\n" + data
	if err := s.writeAnonymousArchive(anonymousReservations, stale); err != nil {
		t.Fatal(err)
	}
	if err := s.writeAnonymousArchive(anonymousReservationsInitialized, "v1\n"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.verifiedReservations(true); !errors.Is(err, command.ErrUnavailable) {
		t.Fatalf("旧归档未核验即升级：%v", err)
	}
	if err := s.writeAnonymousArchive(".legacy-verified.sha256", digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.verifiedReservations(true); err != nil {
		t.Fatal(err)
	}
	const retired = "b4K8p3"
	if occupied, err := s.reserveAnonymousCode(t.Context(), retired); err != nil || occupied {
		t.Fatalf("新码预占失败：%v %v", occupied, err)
	}
	if err := s.writeAnonymousArchive(anonymousReservations, stale); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.verifiedReservations(true); !errors.Is(err, command.ErrUnavailable) {
		t.Fatalf("重启时接受旧归档：%v", err)
	}
	if _, err := s.reserveAnonymousCode(t.Context(), retired); !errors.Is(err, command.ErrUnavailable) {
		t.Fatalf("预占时接受旧归档：%v", err)
	}
	if err := os.Remove(filepath.Join(s.anonymousOccupancyDir, anonymousReservationsInitialized)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.verifiedReservations(true); !errors.Is(err, command.ErrUnavailable) {
		t.Fatalf("丢失最新摘要时接受旧版清册：%v", err)
	}
}

// TestAnonymousArchiveInterruptedBootstrap 新目录和核验过的散件仅在首次建档的断点可重试。
func TestAnonymousArchiveInterruptedBootstrap(t *testing.T) {
	for _, codes := range []map[string]struct{}{{}, {"a3K7p2": {}}} {
		s := &Service{anonymousOccupancyDir: t.TempDir()}
		digest, _ := reservationData(codes)
		for code := range codes {
			if err := s.writeAnonymousArchive(code, ""); err != nil {
				t.Fatal(err)
			}
			if err := s.writeAnonymousArchive(".legacy-verified.sha256", digest); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.writeAnonymousArchive(anonymousReservationsInitialized, "pending - "+digest+"\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.recoverLegacyReservations(int64(len(codes))); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(s.anonymousOccupancyDir, anonymousReservations)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.recoverLegacyReservations(int64(len(codes))); !errors.Is(err, command.ErrUnavailable) {
			t.Fatalf("已有确认摘要时仍重复建档：%v", err)
		}
	}
}

// TestAnonymousArchiveInterruptedWrite 核对归档替换前后中断都能收敛到唯一的当前摘要。
func TestAnonymousArchiveInterruptedWrite(t *testing.T) {
	oldDigest, oldPayload := reservationData(map[string]struct{}{"a3K7p2": {}})
	newDigest, newPayload := reservationData(map[string]struct{}{"a3K7p2": {}, "b4K8p3": {}})
	for digest, payload := range map[string]string{oldDigest: oldPayload, newDigest: newPayload} {
		s := &Service{anonymousOccupancyDir: t.TempDir()}
		if err := s.writeAnonymousArchive(anonymousReservationsInitialized, "pending "+oldDigest+" "+newDigest+"\n"); err != nil {
			t.Fatal(err)
		}
		if err := s.writeAnonymousArchive(anonymousReservations, digest+"\n"+payload); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.verifiedReservations(true); err != nil {
			t.Fatal(err)
		}
		marker, err := os.ReadFile(filepath.Join(s.anonymousOccupancyDir, anonymousReservationsInitialized))
		if err != nil || string(marker) != "v2 "+digest+"\n" {
			t.Fatalf("恢复后未确认唯一摘要：%v", err)
		}
	}
}
