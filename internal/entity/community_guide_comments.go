package entity

import "time"

// CommunityGuideComment 保留稳定评论、回复与各自独立的审核和治理状态。
type CommunityGuideComment struct {
	CommentExperience bool `gorm:"column:comment_experience;not null;default:false;comment:本版启用评论展示新规则" json:"-"`

	ID               string     `gorm:"comment:评论或回复标识"`
	GuideID          string     `gorm:"comment:所评攻略的稳定标识"`
	AuthorID         *string    `gorm:"comment:发言账号"`
	RootID           *string    `gorm:"comment:归属根楼标识"`
	ReplyToCommentID *string    `gorm:"comment:回复指向的原评论标识"`
	Body             string     `gorm:"comment:发言正文"`
	Status           string     `gorm:"comment:当前评论审核与撤回状态"`
	Hidden           bool       `gorm:"comment:运营是否隐藏"`
	Version          int64      `gorm:"comment:评论写入版本"`
	SubmittedAt      time.Time  `gorm:"comment:首次受理时刻"`
	PublishedAt      *time.Time `gorm:"comment:首次审核公开时刻"`
	DecidedBy        *string    `gorm:"comment:审核人员"`
	Reason           string     `gorm:"comment:审核驳回原因"`
	PolicyVersion    *int64     `gorm:"comment:未认证发言受理时的策略版本"`
}

// TableName 返回攻略评论表名。
func (CommunityGuideComment) TableName() string { return "public.community_guide_comments" }
