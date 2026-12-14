package whisper

import (
	"context"
	"crypto/rand"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

const codeAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
const anonymousPrefix = "小鲤鱼"

type anonymousCapabilityKey struct{}

// WithFixedAnonymousCapability 记录客户端已展示跨帖可辨认说明。
func WithFixedAnonymousCapability(ctx context.Context) context.Context {
	return context.WithValue(ctx, anonymousCapabilityKey{}, true)
}

func validAnonymousCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	var letter, number bool
	for _, char := range code {
		if !strings.ContainsRune(codeAlphabet, char) {
			return false
		}
		if char >= '0' && char <= '9' {
			number = true
		} else {
			letter = true
		}
	}
	return letter && number
}

func randomAnonymousCode() (string, error) {
	bound := big.NewInt(int64(len(codeAlphabet)))
	for {
		var candidate [6]byte
		for i := range candidate {
			index, err := rand.Int(rand.Reader, bound)
			if err != nil {
				return "", err
			}
			candidate[i] = codeAlphabet[index.Int64()]
		}
		code := string(candidate[:])
		if validAnonymousCode(code) {
			return code, nil
		}
	}
}

// prepareAnonymousDirectory 只在删除账本已有的私有目录下创建末级目录。
// 并发启动遇到已有路径时同样核对类型和权限，不跟随符号链接或改写旧目录权限。
func prepareAnonymousDirectory(occupancyDir string) error {
	if !filepath.IsAbs(occupancyDir) {
		return command.ErrInvalid
	}
	if err := os.Mkdir(occupancyDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return command.ErrUnavailable
	}
	info, err := os.Lstat(occupancyDir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return command.ErrUnavailable
	}
	if err := flushAnonymousDirectory(filepath.Dir(occupancyDir)); err != nil {
		return command.ErrUnavailable
	}
	return nil
}

// ConfigureAnonymousNames 自动准备占用目录并补齐存量账号。
// 即使目录是新建的，也须先核对数据库与独立清册，防止恢复时重新分配旧码。
func (s *Service) ConfigureAnonymousNames(ctx context.Context, occupancyDir string) error {
	occupancyDir = filepath.Clean(occupancyDir)
	if err := prepareAnonymousDirectory(occupancyDir); err != nil {
		return err
	}
	s.anonymousOccupancyDir = occupancyDir
	if err := s.checkAnonymousRecovery(ctx); err != nil {
		s.anonymousOccupancyDir = ""
		return err
	}
	if err := s.backfillAnonymousNames(ctx); err != nil {
		s.anonymousOccupancyDir = ""
		return err
	}
	return nil
}

func (s *Service) backfillAnonymousNames(ctx context.Context) error {
	var cursor string
	for {
		var accounts []string
		query := s.db.WithContext(ctx).Model(&entity.Account{}).Where("lifecycle='active' AND anonymous_code IS NULL")
		if cursor != "" {
			query = query.Where("id > ?::uuid", cursor)
		}
		if err := query.Order("id").Limit(100).Pluck("id", &accounts).Error; err != nil {
			return err
		}
		if len(accounts) == 0 {
			return nil
		}
		for _, id := range accounts {
			err := s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
				if _, err := command.LockPlan(ctx, db, command.Discovery{Accounts: []string{id}}, s.config.Command.LockTimeout); err != nil {
					return err
				}
				_, _, err := s.assignAnonymousCode(ctx, db, id)
				return err
			})
			if err != nil && !errors.Is(err, command.ErrNotFound) && !errors.Is(err, command.ErrForbidden) {
				return err
			}
		}
		cursor = accounts[len(accounts)-1]
	}
}

func (s *Service) reserveAnonymousCode(ctx context.Context, code string) (occupied bool, err error) {
	err = s.withWatermarkLock(ctx, func() error {
		codes, previous, err := s.verifiedReservations(false)
		if err != nil {
			return command.ErrUnavailable
		}
		if _, occupied = codes[code]; occupied {
			return nil
		}
		// 原子提交完整占用清册。数据库事务失败后也保留该码，不会再次发行。
		codes[code] = struct{}{}
		return s.writeReservations(codes, previous)
	})
	return
}

func (s *Service) assignAnonymousCode(ctx context.Context, db *gorm.DB, accountID string) (string, int64, error) {
	var account entity.Account
	db = db.WithContext(ctx)
	err := db.Select("id", "anonymous_code", "anonymous_code_generation", "lifecycle").Where("id=?", accountID).Take(&account).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && account.Lifecycle != "active" {
		return "", 0, command.ErrNotFound
	}
	if err != nil {
		return "", 0, err
	}
	if account.AnonymousCode != nil {
		code := *account.AnonymousCode
		if !validAnonymousCode(code) || account.AnonymousCodeGeneration == nil {
			return "", 0, command.ErrUnavailable
		}
		if err := s.checkCodeReservation(code); err != nil {
			return "", 0, err
		}
		return code, *account.AnonymousCodeGeneration, nil
	}
	for range 24 {
		code, err := randomAnonymousCode()
		if err != nil {
			return "", 0, err
		}
		occupied, err := s.reserveAnonymousCode(ctx, code)
		if err != nil {
			return "", 0, err
		}
		if occupied {
			continue
		}
		var generation int64
		if err = db.Raw("UPDATE public.anonymous_code_watermark SET generation=generation+1 WHERE id=1 RETURNING generation").Scan(&generation).Error; err != nil {
			return "", 0, err
		}
		if generation <= 0 {
			return "", 0, command.ErrUnavailable
		}
		result := db.Model(&entity.Account{}).Where("id=? AND anonymous_code IS NULL AND lifecycle='active'", accountID).Updates(map[string]any{
			"anonymous_code": code, "anonymous_code_generation": generation,
		})
		if result.Error != nil {
			return "", 0, result.Error
		}
		if result.RowsAffected != 1 {
			return "", 0, command.ErrRetry
		}
		return code, generation, nil
	}
	return "", 0, command.ErrUnavailable
}

func (s *Service) checkCodeReservation(code string) error {
	codes, _, err := s.readReservations()
	if _, found := codes[code]; err != nil || !found {
		return command.ErrUnavailable
	}
	return nil
}

func (s *Service) checkAnonymousWrite(ctx context.Context, tx *command.Tx, mode string) error {
	if s.anonymousOccupancyDir == "" || mode != "anonymous" {
		return nil
	}
	if ctx.Value(anonymousCapabilityKey{}) != true {
		return command.ErrClientUpgradeRequired
	}
	_, _, err := s.assignAnonymousCode(ctx, tx.DB(), tx.Actor().ID)
	return err
}

// PreassignAnonymousName 在已有身份事务中为登录账号补齐匿名码。
func (s *Service) PreassignAnonymousName(ctx context.Context, db *gorm.DB, accountID string) error {
	if s.anonymousOccupancyDir == "" {
		return nil
	}
	_, _, err := s.assignAnonymousCode(ctx, db, accountID)
	return err
}

// AnonymousName 返回本人可公开署名并补齐首次分配。
func (s *Service) AnonymousName(ctx context.Context, token, rid string) (displayName string, err error) {
	defer s.completed("anonymous_name", rid, time.Now(), &err)
	if !s.config.Enabled || s.anonymousOccupancyDir == "" {
		return "", ErrModuleUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, s.config.Command.Timeout)
	defer cancel()
	var generation int64
	err = s.db.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		var now time.Time
		if err := db.Raw("SELECT clock_timestamp()").Scan(&now).Error; err != nil {
			return err
		}
		actor, err := reader(ctx, db, token, now, false)
		if err != nil {
			return err
		}
		tx, err := command.LockPlan(ctx, db, command.Discovery{Accounts: []string{actor.ID}}, s.config.Command.LockTimeout)
		if err != nil {
			return err
		}
		locked, err := reader(ctx, db, token, tx.Now(), false)
		if err != nil {
			return err
		}
		if locked.ID != actor.ID {
			return command.ErrUnauthenticated
		}
		code, issued, err := s.assignAnonymousCode(ctx, db, actor.ID)
		if err == nil {
			displayName = anonymousPrefix + code
			generation = issued
		}
		return err
	})
	if err != nil {
		return "", err
	}
	if err = s.witnessAnonymousGeneration(ctx, generation); err != nil {
		return "", err
	}
	return displayName, nil
}

func (s *Service) fixedIdentity(ctx context.Context, identity PublicIdentity, mode string, account entity.Account) (PublicIdentity, error) {
	if s.anonymousOccupancyDir == "" || mode != "anonymous" {
		return identity, nil
	}
	if account.AnonymousCode == nil || account.AnonymousCodeGeneration == nil || !validAnonymousCode(*account.AnonymousCode) {
		return PublicIdentity{}, command.ErrNotFound
	}
	if err := s.checkCodeReservation(*account.AnonymousCode); err != nil {
		return PublicIdentity{}, err
	}
	if err := s.witnessAnonymousGeneration(ctx, *account.AnonymousCodeGeneration); err != nil {
		return PublicIdentity{}, err
	}
	identity.Label = anonymousPrefix + *account.AnonymousCode
	return identity, nil
}
