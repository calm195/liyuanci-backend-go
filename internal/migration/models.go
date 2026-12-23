package migration

import "github.com/calm195/liyuanci-backend-go/internal/entity"

// businessModels 是结构校验与空库回退保护使用的业务实体清单；每次返回新实例，注册顺序保持稳定。
// 恢复日志和集成探针由各自入口管理，不能混入业务库结构校验；本清单不会创建或修改表结构。
func businessModels() []any {
	return []any{
		&entity.ContentPublishingPolicy{}, &entity.ContentPublishingPolicyAction{},
		&entity.ContentHashtag{}, &entity.ContentHashtagBackfill{},
		&entity.ContentFavorite{}, &entity.ContentStatistic{}, &entity.ContentViewEvent{}, &entity.WishComment{}, &entity.WishCommentVersion{}, &entity.ContentCommentNotice{},
		&entity.MatchmakingActivity{},
		&entity.MatchmakingEnrollment{},
		&entity.MatchmakingProfile{},
		&entity.MatchmakingTrait{},
		&entity.MatchmakingTraitMaintenanceAudit{},
		&entity.MatchmakingAutoJob{},
		&entity.MatchmakingTraitSelection{},
		&entity.MatchmakingPair{},
		&entity.MatchmakingMember{},
		&entity.MatchmakingTemplate{},
		&entity.MatchmakingLibraryTask{},
		&entity.MatchmakingTask{},
		&entity.MatchmakingOpen{},
		&entity.MatchmakingAudit{},

		&entity.DisplayDictionary{},
		&entity.DisplayDictionaryItem{},
		&entity.DisplayDictionaryAction{},
		&entity.RandomProfileImage{},
		&entity.RandomProfileAvatar{},
		&entity.RandomProfileWord{},
		&entity.RandomProfileAction{},
		&entity.Account{},
		&entity.AnonymousCodeWatermark{},

		&entity.AccountAvatar{},

		&entity.ModuleGuide{},

		&entity.ModuleGuideAcknowledgement{},

		&entity.WhisperPreference{},

		&entity.WhisperNicknameVersion{},

		&entity.WhisperPost{},

		&entity.WhisperPostVersion{},
		&entity.WhisperImage{},
		&entity.WhisperVersionImage{},

		&entity.WhisperAlias{},

		&entity.WhisperComment{},

		&entity.WhisperCommentVersion{},

		&entity.WhisperHug{},

		&entity.WhisperCapsule{},

		&entity.WhisperNotificationRef{},

		&entity.IdentityLookupKey{},

		&entity.IdentitySecret{},

		&entity.IdentityLookupClaim{},

		&entity.IdentityName{},

		&entity.AdminAccount{},

		&entity.AdminRoleBinding{},

		&entity.Session{},

		&entity.Asset{},

		&entity.StudentCardPayload{},

		&entity.IdentityReview{},

		&entity.Block{},
		&entity.InteractionBlockPolicy{},

		&entity.Penalty{},

		&entity.Appeal{},

		&entity.TaskBoxEvent{},
		&entity.TaskBoxOwnerSlot{},
		&entity.Wish{},
		&entity.ContentVisibilityAction{},

		&entity.WishVersion{},
		&entity.WishImage{},
		&entity.WishVersionImage{},

		&entity.Application{},

		&entity.Match{},

		&entity.Conversation{},
		&entity.ConversationRead{},

		&entity.Message{},

		&entity.StoryVersion{},

		&entity.StoryView{},
		&entity.WishDetailView{},
		&entity.WishSupport{},

		&entity.ShareLink{},

		&entity.ContentRegistry{},

		&entity.WordlistVersion{},

		&entity.WordlistEntry{},

		&entity.WordlistHead{},

		&entity.ModerationTask{},

		&entity.ModerationScan{},

		&entity.Report{},

		&entity.ReportType{},

		&entity.ContentRestriction{},

		&entity.PrivacyHold{},

		&entity.WorkItem{},

		&entity.OutboxEvent{},

		&entity.ConsumerReceipt{},

		&entity.Notification{},

		&entity.DeliveryAttempt{},

		&entity.CommandReceipt{},
		&entity.CommentSeal{},

		&entity.LearningCollege{},
		&entity.LearningTeacher{},
		&entity.LearningCourse{},
		&entity.LearningOffering{},
		&entity.LearningEntry{},
		&entity.LearningEntryCategory{},
		&entity.LearningStyleVote{},
		&entity.LearningApplication{},
		&entity.LearningOfferingComment{},
		&entity.LearningCourseComment{},
		&entity.LearningStyleIntent{},
		&entity.ResourceCategory{},
		&entity.ResourceSubmissionQR{},
		&entity.CommunityGuide{},
		&entity.CommunityGuideAttempt{},
		&entity.CommunityGuideImage{},
		&entity.CommunityGuideLike{},
		&entity.CommunityGuideComment{},
		&entity.CommunityGuideRecommendationSetting{},
		&entity.CommunityGuideAction{},
		&entity.CollectionEvent{},
		&entity.CommunityBannerAsset{},
		&entity.CommunityBannerAssetImage{},
		&entity.CommunityHomeBanner{},
		&entity.CommunityHomeHero{},
		&entity.ShareConfigState{}, &entity.ShareConfigRelease{},
		&entity.CollectionSubmission{},
		&entity.CollectionSubmissionAction{},
		&entity.CollectionConfigurationAction{},
		&entity.ResourceMaterial{},
		&entity.ResourceFile{},
		&entity.ResourceFeedback{},
		&entity.Feedback{},
		&entity.ResourceAudit{},

		&entity.AccessAudit{},
		&entity.TaskBoxEntry{},
		&entity.TaskBoxLog{},

		&entity.DeletionJob{},
		&entity.DeletionObjectItem{},
		&entity.StudentMediaReservation{},

		&entity.AdminAccountAction{},

		&entity.StudentLoginExchange{},

		&entity.SchemaMigration{},

		&entity.CareResourceVersion{},
		&entity.CareCard{},

		&entity.CrisisDelivery{},

		&entity.EvidenceCase{},

		&entity.EvidenceCrisisCase{},

		&entity.EvidenceAsset{},

		&entity.EvidenceItem{},

		&entity.EvidenceAction{},
	}
}
