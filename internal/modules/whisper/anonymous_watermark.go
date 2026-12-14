package whisper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

func (s *Service) readIssuedGeneration() (int64, error) {
	data, err := os.ReadFile(filepath.Join(s.anonymousOccupancyDir, ".issued"))
	if err != nil {
		return 0, err
	}
	generation, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || generation < 0 || len(data) > 22 {
		return 0, command.ErrUnavailable
	}
	return generation, nil
}

func flushAnonymousDirectory(directory string) error {
	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (s *Service) writeIssuedGeneration(generation int64) error {
	return s.writeAnonymousArchive(".issued", strconv.FormatInt(generation, 10)+"\n")
}

func (s *Service) writeAnonymousArchive(name, data string) error {
	file, err := os.CreateTemp(s.anonymousOccupancyDir, ".archive-pending-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err = file.WriteString(data); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = os.Rename(file.Name(), filepath.Join(s.anonymousOccupancyDir, name)); err != nil {
		return err
	}
	return flushAnonymousDirectory(s.anonymousOccupancyDir)
}

const anonymousReservations = ".reservations"
const anonymousReservationsInitialized = ".reservations-initialized"

func reservationData(codes map[string]struct{}) (string, string) {
	payload := strings.Join(slices.Sorted(maps.Keys(codes)), "\n")
	digest := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(digest[:]), payload
}

func (s *Service) readReservations() (map[string]struct{}, string, error) {
	data, err := os.ReadFile(filepath.Join(s.anonymousOccupancyDir, anonymousReservations))
	if err != nil {
		return nil, "", err
	}
	digest, payload, found := strings.Cut(string(data), "\n")
	actual := sha256.Sum256([]byte(payload))
	if !found || hex.EncodeToString(actual[:]) != digest {
		return nil, "", command.ErrUnavailable
	}
	codes := make(map[string]struct{})
	if payload == "" {
		return codes, digest, nil
	}
	previous := ""
	for _, code := range strings.Split(payload, "\n") {
		if !validAnonymousCode(code) || previous >= code {
			return nil, "", command.ErrUnavailable
		}
		codes[code] = struct{}{}
		previous = code
	}
	return codes, digest, nil
}

// verifiedReservations 在占用锁内核对独立摘要。旧版非空归档也须有外部核验的清册。
func (s *Service) verifiedReservations(startup bool) (map[string]struct{}, string, error) {
	codes, digest, err := s.readReservations()
	if err != nil {
		return nil, "", err
	}
	marker, err := os.ReadFile(filepath.Join(s.anonymousOccupancyDir, anonymousReservationsInitialized))
	if err != nil {
		return nil, "", command.ErrUnavailable
	}
	switch {
	case string(marker) == "v2 "+digest+"\n":
		return codes, digest, nil
	case startup && string(marker) == "v1\n":
		if len(codes) != 0 && !s.legacyDigestVerified(digest) {
			return nil, "", command.ErrUnavailable
		}
	default:
		// 新旧清册均通过原子替换落盘。只有确认前发生中断才允许二者之一。
		parts := strings.Fields(string(marker))
		if len(parts) != 3 || parts[0] != "pending" || (digest != parts[1] && digest != parts[2]) {
			return nil, "", command.ErrUnavailable
		}
	}
	return codes, digest, s.confirmReservations(digest)
}

func (s *Service) legacyDigestVerified(digest string) bool {
	verified, err := os.ReadFile(filepath.Join(s.anonymousOccupancyDir, ".legacy-verified.sha256"))
	return err == nil && strings.TrimSpace(string(verified)) == digest
}

func (s *Service) confirmReservations(digest string) error {
	return s.writeAnonymousArchive(anonymousReservationsInitialized, "v2 "+digest+"\n")
}

// writeReservations 仅在新摘要持久化后允许提交分配。事务回滚不会回退清册或摘要。
func (s *Service) writeReservations(codes map[string]struct{}, previous string) error {
	digest, payload := reservationData(codes)
	if previous == "" {
		previous = "-"
	}
	if err := s.writeAnonymousArchive(anonymousReservationsInitialized, "pending "+previous+" "+digest+"\n"); err != nil {
		return err
	}
	if err := s.writeAnonymousArchive(anonymousReservations, digest+"\n"+payload); err != nil {
		return err
	}
	return s.confirmReservations(digest)
}

// recoverLegacyReservations 仅在独立清册核对过的旧目录或全新目录中建立归档。
func (s *Service) recoverLegacyReservations(generation int64) (map[string]struct{}, error) {
	entries, err := os.ReadDir(s.anonymousOccupancyDir)
	if err != nil {
		return nil, err
	}
	codes := make(map[string]struct{})
	var pending string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".archive-pending-") {
			continue
		}
		switch name {
		case ".issued", ".issued.lock", ".legacy-verified.sha256":
			continue
		case anonymousReservationsInitialized:
			data, err := os.ReadFile(filepath.Join(s.anonymousOccupancyDir, name))
			if err != nil || len(data) == 0 {
				return nil, command.ErrUnavailable
			}
			pending = string(data)
			continue
		}
		code := name
		if len(name) == 12 {
			decoded, err := hex.DecodeString(name)
			if err != nil {
				return nil, command.ErrUnavailable
			}
			code = string(decoded)
		}
		info, err := entry.Info()
		if err != nil || !validAnonymousCode(code) || !info.Mode().IsRegular() || info.Size() != 0 {
			return nil, command.ErrUnavailable
		}
		codes[code] = struct{}{}
	}
	digest, _ := reservationData(codes)
	// 只容许首次建档写入清册之前中断。已确认的独立摘要不能用旧清册替换。
	if pending != "" && pending != "pending - "+digest+"\n" {
		return nil, command.ErrUnavailable
	}
	if generation > 0 || len(codes) > 0 {
		// 摘要来自核对过的历史占用清册，不能由疑似缺件的本目录直接生成。
		if !s.legacyDigestVerified(digest) {
			return nil, command.ErrUnavailable
		}
	}
	if int64(len(codes)) < generation {
		return nil, command.ErrUnavailable
	}
	return codes, s.writeReservations(codes, "")
}

func (s *Service) withWatermarkLock(ctx context.Context, run func() error) error {
	lock, err := os.OpenFile(filepath.Join(s.anonymousOccupancyDir, ".issued.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	return run()
}

func (s *Service) checkAnonymousRecovery(ctx context.Context) error {
	return s.withWatermarkLock(ctx, func() error {
		var row entity.AnonymousCodeWatermark
		if err := s.db.WithContext(ctx).Where("id=1").Take(&row).Error; err != nil {
			return command.ErrUnavailable
		}
		codes, _, err := s.verifiedReservations(true)
		if errors.Is(err, os.ErrNotExist) {
			codes, err = s.recoverLegacyReservations(row.Generation)
		}
		if err != nil || int64(len(codes)) < row.Generation {
			return command.ErrUnavailable
		}
		issued, err := s.readIssuedGeneration()
		if errors.Is(err, os.ErrNotExist) && row.Generation == 0 && len(codes) == 0 {
			return s.writeIssuedGeneration(0)
		}
		if err != nil || issued > row.Generation {
			return command.ErrUnavailable
		}
		return nil
	})
}

func (s *Service) witnessAnonymousGeneration(ctx context.Context, generation int64) error {
	observed, err := s.readIssuedGeneration()
	if err != nil {
		return command.ErrUnavailable
	}
	if observed >= generation {
		return nil
	}
	return s.withWatermarkLock(ctx, func() error {
		observed, err := s.readIssuedGeneration()
		if err != nil {
			return err
		}
		if observed >= generation {
			return nil
		}
		// 只有已提交映射到达公开投影，单调发行水位才可在独立存储推进。
		return s.writeIssuedGeneration(generation)
	})
}
