package moderation_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
	"github.com/calm195/liyuanci-backend-go/internal/httpapi"
	"github.com/calm195/liyuanci-backend-go/internal/modules/privacy"
	"github.com/calm195/liyuanci-backend-go/internal/platform/securedata"
)

type accountSink func(context.Context, string, string, string) error

func (f accountSink) EraseAccountObject(ctx context.Context, domain, key, version string) error {
	return f(ctx, domain, key, version)
}

// 在真实事务和受限清理角色下覆盖外部失败、迟到写入、进度损坏和只恢复文件的场景。
func verifyAccountObjects(t *testing.T, root, db *gorm.DB, codec *securedata.Codec, cfg privacy.Config, student func() (string, string)) {
	ctx := context.Background()
	logger := zap.NewNop()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	owner, token := student()
	peer, _ := student()
	avatar, other, wish, whisper, card, cardKey := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	digest := "sha256:" + strings.Repeat("a", 64)
	deadline := time.Now().Add(time.Hour)
	for id, person := range map[string]string{avatar: owner, other: peer} {
		must(root.Create(&entity.AccountAvatar{ID: id, OwnerID: &person, ObjectKey: "avatars/" + id + ".png", ObjectVersion: digest, ByteSize: 128, RemovableAfter: deadline}).Error)
	}
	env, e := codec.Encrypt(ctx, securedata.Binding{Purpose: "student_card_key", ObjectID: card, Version: 1}, []byte(cardKey))
	must(e)
	raw, e := json.Marshal(env)
	must(e)
	must(root.Create(&entity.Asset{ID: card, OwnerID: owner, Purpose: "student_card", EncryptedObjectKey: raw, ObjectVersion: "pending", WrappedKeyRef: "synthetic-wrap"}).Error)
	must(root.Create(&entity.WishImage{ID: wish, OwnerID: &owner, ObjectKey: "wish-images/" + wish + "/original", ByteSize: 128, Width: 32, Height: 32, RemovableAfter: deadline}).Error)
	must(root.Create(&entity.WhisperImage{ID: whisper, OwnerID: &owner, ObjectKey: "whisper-images/" + whisper + "/original", ByteSize: 128, Width: 32, Height: 32, RemovableAfter: deadline}).Error)
	dir := t.TempDir()
	must(os.Chmod(dir, 0700))
	journal, e := privacy.NewFileJournal(filepath.Join(dir, "account.json"), codec, logger)
	must(e)
	service := func(store privacy.AccountObjects) *privacy.Service {
		cfg.AccountObjects = store
		s, e := privacy.New(db, journal, codec, logger, cfg)
		must(e)
		return s
	}
	s := service(nil)
	stagedID := strings.Repeat("c", 64)
	must(root.Create(&entity.StudentMediaReservation{ID: stagedID, OwnerID: owner, Purpose: "wish", UploadUntil: time.Now().Add(-time.Minute)}).Error)
	accepted, e := s.Request(ctx, token, uuid.NewString(), "request", privacy.DeletionInput{Confirmation: "delete_account", ExpectedVersion: 1})
	must(e)
	job, _, _ := strings.Cut(accepted.Receipt, ".")
	// 受理后、清理前恢复到上传前，账号仍在而直传预约和头像只存在于独立清单。
	must(root.Where("id=?", avatar).Delete(&entity.AccountAvatar{}).Error)
	must(root.Where("id=?", stagedID).Delete(&entity.StudentMediaReservation{}).Error)
	due := func() {
		must(root.Model(&entity.DeletionJob{}).Where("job_id=?", job).Update("next_at", time.Now().Add(-time.Second)).Error)
	}
	status := func(want, scope string) {
		t.Helper()
		result, e := s.Status(ctx, "status", accepted.Receipt)
		must(e)
		if result.Status != want || result.CompletionScope != scope {
			t.Fatal("回执口径或状态错误", result)
		}
		router := httpapi.New(logger, func(context.Context) error { return nil })
		must(httpapi.RegisterPrivacy(router, s))
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/deletion-receipts/"+accepted.Receipt, nil))
		if rr.Code != 200 || rr.Header().Get("Deletion-Completion-Scope") != scope || rr.Header().Get("Cache-Control") != "no-store" ||
			strings.Contains(rr.Body.String(), scope) || strings.Contains(rr.Body.String(), owner) || strings.Contains(rr.Body.String(), job) {
			t.Fatal("匿名回执暴露额外字段或响应头不符")
		}
	}
	check := func(table, cond string, arg any, want int64) {
		t.Helper()
		var n int64
		must(root.Table(table).Where(cond, arg).Count(&n).Error)
		if n != want {
			t.Fatalf("%s 条目数 %d，期望 %d", table, n, want)
		}
	}
	// 旧清理器不能先删掉全部归属再进入核验，数据库必须让整笔事务回滚。
	if root.Model(&entity.DeletionJob{}).Where("job_id=?", job).Updates(map[string]any{"phase": "verifying", "subject_ref": nil}).Error == nil {
		t.Fatal("无清单却允许移交待核验任务")
	}
	// 历史口径的存量任务继续允许原来的过渡。
	legacy := entity.DeletionJob{JobID: uuid.NewString(), Scope: "account", Phase: "verifying", TargetRef: &other, ExpiresAt: deadline}
	must(root.Create(&legacy).Error)
	must(root.Model(&legacy).Updates(map[string]any{"phase": "completed", "target_ref": nil}).Error)
	// 模拟旧清理器直接提交完成，数据库必须拒绝。
	if root.Model(&entity.DeletionJob{}).Where("job_id=?", job).Updates(map[string]any{"phase": "completed", "subject_ref": nil, "target_ref": nil}).Error == nil {
		t.Fatal("无清单却允许完成")
	}
	if _, e = s.ProcessNext(ctx, "account"); !errors.Is(e, command.ErrUnavailable) {
		t.Fatal("缺失适配器仍推进完成", e)
	}
	status("processing", "online")
	check("public.accounts", "id=?", owner, 0)
	check("public.account_avatars", "owner_id=?", peer, 1)
	check("public.deletion_object_items", "job_id=?", job, 11)
	check("public.deletion_object_items", "job_id=? AND verified_at IS NOT NULL", job, 0)
	paths, e := filepath.Glob(filepath.Join(dir, "*.objects"))
	must(e)
	if len(paths) != 1 {
		t.Fatal("清单文件缺失")
	}
	manifest, e := os.ReadFile(paths[0])
	must(e)
	if bytes.Contains(manifest, []byte(owner)) || bytes.Contains(manifest, []byte(wish)) || bytes.Contains(manifest, []byte(cardKey)) {
		t.Fatal("清单存在明文")
	}
	want := map[string]string{"avatars/" + avatar + ".png": "avatar", cardKey: "student_card", "media-staging/" + stagedID: "staging"}
	for domain, id := range map[string]string{"wish": wish, "whisper": whisper} {
		for _, part := range []string{"/original", "/thumbnail", "/preview", ""} {
			want[domain+"-images/"+id+part] = domain
		}
	}
	seen := map[string]bool{}
	lost, late := true, true
	s = service(accountSink(func(ctx context.Context, domain, key, version string) error {
		if want[key] != domain || domain == "avatar" && version != digest || domain == "student_card" && version != "pending" {
			t.Error("删除了未知域或错误版本")
			return command.ErrInvalid
		}
		seen[key] = true
		if lost {
			lost = false
			return command.ErrUnavailable
		}
		if late {
			late = false
			// 外部删除进行中由另一个租约接替，本次返回不得覆盖新代次。
			result := root.Exec(`UPDATE public.deletion_object_items
				SET lease_version=lease_version+1,lease_until=NULL WHERE job_id=? AND lease_until IS NOT NULL`, job)
			must(result.Error)
			if result.RowsAffected != 1 {
				t.Fatal("未以单对象租约执行")
			}
		}
		return ctx.Err()
	}))
	due()
	if _, e = s.ProcessNext(ctx, "account"); e == nil {
		t.Fatal("删除回包丢失仍完成")
	}
	status("processing", "online")
	due()
	if _, e = s.ProcessNext(ctx, "account"); e == nil {
		t.Fatal("旧代次返回仍完成")
	}
	status("processing", "online")
	check("public.deletion_object_items", "job_id=? AND verified_at IS NOT NULL", job, 0)
	due()
	_, e = s.ProcessNext(ctx, "account")
	must(e)
	status("completed", "online")
	if len(seen) != 11 {
		t.Fatal("遗漏图片、学生卡或历史密文")
	}
	check("public.deletion_object_items", "job_id=? AND verified_at IS NOT NULL", job, 11)
	// 已确认意图在只恢复了文件、主体行仍为空时也必须重新核验。
	clear(seen)
	_, e = s.Recover(ctx, "", 100, "account")
	must(e)
	status("processing", "online")
	_, e = s.ProcessNext(ctx, "account")
	must(e)
	status("completed", "online")
	if len(seen) != 11 {
		t.Fatal("恢复没有重验线上文件")
	}
	// 显式恢复第三项出错，重开账本接续同一轮，不重复核销已经完成的两项。
	round, e := journal.AccountRecoveryRound(ctx, true)
	must(e)
	_, e = s.RecoverAccountRound(ctx, "", 100, round)
	must(e)
	verified := map[string]bool{}
	rejectThird := true
	resume := service(accountSink(func(_ context.Context, domain, key, version string) error {
		if want[key] != domain || verified[key] {
			t.Fatal("同轮重复核验或误删其他对象")
		}
		if len(verified) == 2 && rejectThird {
			rejectThird = false
			return command.ErrUnavailable
		}
		verified[key] = true
		return nil
	}))
	if _, e = resume.ProcessNext(ctx, "account"); e == nil {
		t.Fatal("第三项失败仍完成")
	}
	check("public.deletion_object_items", "job_id=? AND verified_at IS NOT NULL", job, 2)
	reopened, e := privacy.NewFileJournal(filepath.Join(dir, "account.json"), codec, logger)
	must(e)
	resumed, e := reopened.AccountRecoveryRound(ctx, true)
	must(e)
	if resumed != round {
		t.Fatal("中断后未保留恢复轮次")
	}
	_, e = resume.RecoverAccountRound(ctx, "", 100, resumed)
	must(e)
	check("public.deletion_object_items", "job_id=? AND verified_at IS NOT NULL", job, 2)
	due()
	_, e = resume.ProcessNext(ctx, "account")
	must(e)
	if len(verified) != len(want) {
		t.Fatal("恢复缺项")
	}
	_, e = resume.RecoverAccountRound(ctx, "", 100, resumed)
	must(e)
	status("completed", "online")
	must(reopened.FinishAccountRecovery(ctx, resumed))
	fresh, e := journal.AccountRecoveryRound(ctx, true)
	must(e)
	if fresh == round {
		t.Fatal("另一轮恢复复用了原有进度")
	}
	if journal.FinishAccountRecovery(ctx, round) == nil {
		t.Fatal("过期轮次结束了本轮恢复")
	}
	_, e = s.RecoverAccountRound(ctx, "", 100, fresh)
	must(e)
	status("processing", "online")
	clear(seen)
	_, e = s.ProcessNext(ctx, "account")
	must(e)
	if len(seen) != len(want) {
		t.Fatal("新一轮未核验全部对象")
	}
	must(journal.FinishAccountRecovery(ctx, fresh))
	// 缺少进度行不得通过，显式恢复以原密文重新登记完整清单。
	_, e = s.Recover(ctx, "", 100, "account")
	must(e)
	_, e = service(nil).ProcessNext(ctx, "account")
	if e == nil {
		t.Fatal("重验未使用适配器")
	}
	must(root.Exec("DELETE FROM public.deletion_object_items WHERE job_id=? AND item_hash=(SELECT item_hash FROM public.deletion_object_items WHERE job_id=? LIMIT 1)", job, job).Error)
	due()
	if _, e = s.ProcessNext(ctx, "account"); e == nil {
		t.Fatal("漏项后仍确认完成")
	}
	status("processing", "online")
	_, e = s.Recover(ctx, "", 100, "account")
	must(e)
	_, e = s.ProcessNext(ctx, "account")
	must(e)
	status("completed", "online")
	// 整行任务和全部进度都随旧快照丢失，重建仍沿用加密意图中的受理期限。
	var original, restored entity.DeletionJob
	must(root.Where("job_id=?", job).Take(&original).Error)
	must(root.Where("job_id=?", job).Delete(&entity.DeletionJob{}).Error)
	_, e = s.Recover(ctx, "", 100, "account")
	must(e)
	status("processing", "online")
	_, e = s.ProcessNext(ctx, "account")
	must(e)
	status("completed", "online")
	must(root.Where("job_id=?", job).Take(&restored).Error)
	if !restored.ExpiresAt.Equal(original.ExpiresAt) {
		t.Fatal("回执期限随恢复发生改变")
	}
	// 密文文件不可读时，已完成标记不足以开放入口。
	var completed entity.DeletionJob
	must(root.Where("job_id=?", job).Take(&completed).Error)
	intents, e := journal.AllIntents(ctx, "", 10)
	must(e)
	must(privacy.CheckObjectRecovery(ctx, journal, intents[0], completed.ManifestHash))
	must(os.Rename(paths[0], paths[0]+".away"))
	if privacy.CheckObjectRecovery(ctx, journal, intents[0], completed.ManifestHash) == nil {
		t.Fatal("缺失清单仍通过恢复检查")
	}
	must(os.Rename(paths[0]+".away", paths[0]))
	// 检验旧回执缺少文件声明时仍能按数据库口径查询。
	must(root.Model(&entity.DeletionJob{}).Where("job_id=?", job).Updates(map[string]any{"online_cleanup": false, "manifest_hash": nil, "objects_verified": false}).Error)
	status("completed", "database")
	if _, e = s.Recover(ctx, "", 100, "account"); e == nil {
		t.Fatal("账本与数据库口径矛盾应保持隔离")
	}
	// 尚有独占上传预约时，即使清理器已运行也不能提前删除或完成。
	pending, token := student()
	uploading := uuid.NewString()
	must(root.Create(&entity.AccountAvatar{ID: uploading, OwnerID: &pending, ObjectKey: "avatars/" + uploading + ".png",
		ObjectVersion: digest, ByteSize: 128, UploadUntil: &deadline, RemovableAfter: deadline}).Error)
	must(root.Create(&entity.StudentMediaReservation{ID: strings.Repeat("d", 64), OwnerID: pending, Purpose: "avatar", UploadUntil: deadline}).Error)
	accepted, e = s.Request(ctx, token, uuid.NewString(), "late-upload", privacy.DeletionInput{Confirmation: "delete_account", ExpectedVersion: 1})
	must(e)
	job, _, _ = strings.Cut(accepted.Receipt, ".")
	_, e = s.ProcessNext(ctx, "account")
	must(e)
	status("processing", "online")
	check("public.deletion_object_items", "job_id=? AND available_at>clock_timestamp() AND lease_version=0 AND verified_at IS NULL", job, 2)
	check("public.student_media_reservations", "owner_id=?", pending, 0)
}
