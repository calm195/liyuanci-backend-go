package wish

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/calm195/liyuanci-backend-go/internal/contentquery"
	"github.com/calm195/liyuanci-backend-go/internal/entity"
	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

// HashtagItem 只包含原业务允许公开的展示字段，永不返回账号或互动状态。
type HashtagItem struct {
	TaskBoxFields
	Kind        string    `json:"kind"`
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Summary     string    `json:"summary"`
	AuthorLabel string    `json:"author_label"`
	PublishedAt time.Time `json:"published_at"`
}

// HashtagPage 是三种内容共用的稳定游标页面。
type HashtagPage struct {
	Items      []HashtagItem `json:"items"`
	NextCursor *string       `json:"next_cursor"`
}

// HashtagWhisperRead 在调用者的公开读取快照内投影悄悄话；模块未启用时跳过其候选。
type HashtagWhisperRead func(context.Context, *gorm.DB, time.Time, string) (title, body, label string, version int64, err error)

func hashtagName(raw string) (string, error) {
	name := raw
	if strings.HasPrefix(name, "#") || strings.HasPrefix(name, "＃") {
		_, size := utf8.DecodeRuneInString(name)
		name = name[size:]
	}
	// 两种井号都只允许一次，名字长度在规范化前计数。
	if !utf8.ValidString(name) || len(name) == 0 || utf8.RuneCountInString(name) > 20 {
		return "", command.ErrInvalid
	}
	for _, r := range name {
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			return "", command.ErrInvalid
		}
	}
	return name, nil
}

func (s *Service) hashtagScope(key, token string, identity bool) string {
	m := hmac.New(sha256.New, s.receiptKey)
	fields, _ := json.Marshal([]any{"content.hashtags.time.v1", key, token, identity})
	m.Write(fields)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// Hashtags 从同一数据库快照读取候选及其权威投影。所有来源共用一个排序位置，失效候选不消耗页面名额。
func (s *Service) Hashtags(ctx context.Context, token, rid, rawTag, position string, limit int, whisper HashtagWhisperRead) (out HashtagPage, err error) {
	defer s.queryDone("hashtags.list", rid, time.Now(), &err)
	name, err := hashtagName(rawTag)
	if err != nil || limit < 1 || limit > 50 {
		return out, command.ErrInvalid
	}
	err = s.readTransaction(ctx, func(db *gorm.DB, now time.Time) error {
		if token != "" {
			if _, e := currentReader(ctx, db, token, now); e != nil {
				return e
			}
		}
		// 存量候选全部核对后才开放聚合，避免把不完整结果误报为无内容。
		var pending bool
		if e := db.Raw("SELECT EXISTS(SELECT 1 FROM public.content_hashtag_backfill)").Scan(&pending).Error; e != nil {
			return e
		}
		if pending {
			return command.ErrUnavailable
		}
		// 与回填和发布事务共用数据库 Unicode 版本及规范化规则。
		var key string
		if e := db.Raw("SELECT translate(normalize(?,NFKC),'ABCDEFGHIJKLMNOPQRSTUVWXYZ','abcdefghijklmnopqrstuvwxyz')", name).Scan(&key).Error; e != nil {
			return e
		}
		scope := s.hashtagScope(key, token, identitySupported(ctx))
		if TaskBoxSupported(ctx) {
			scope += "/task-box"
		}
		after, e := s.decodeCursor(position, scope)
		if e != nil {
			return e
		}
		if position != "" && (after.PublishedAt.IsZero() || hashtagKind(after.Score) == "") {
			return command.ErrInvalid
		}
		out.Items = []HashtagItem{}
		const batchSize = 64
		var last pageCursor
		for {
			// 心愿自然到期不会触发索引更新；在分页前按本次读取的时间剔除，故事只复核父标题版本。
			q := db.Where("tag_key=?", key).
				Where(`(kind <> 'wish' OR EXISTS (
					SELECT 1 FROM public.wishes w WHERE w.id=target_id AND (w.expires_at>? OR (? AND w.task_box_event_id IS NOT NULL))))`, now, TaskBoxSupported(ctx)).
				Where(`(kind <> 'story' OR EXISTS (
					SELECT 1 FROM public.wishes parent WHERE parent.id=target_id AND parent.current_content_version=title_version))`)
			if after.ID != "" {
				q = q.Where("(published_at,kind,target_id)<(?,?,?::uuid)", after.PublishedAt, hashtagKind(after.Score), after.ID)
			}
			var candidates []entity.ContentHashtag
			if e = q.Order("published_at DESC,kind DESC,target_id DESC").Limit(batchSize).Find(&candidates).Error; e != nil {
				return e
			}
			for _, candidate := range candidates {
				after = pageCursor{PublishedAt: candidate.PublishedAt, ID: candidate.TargetID, Score: hashtagRank(candidate.Kind), Scope: scope}
				item, e := s.hashtagItem(ctx, db, now, candidate, whisper)
				if errors.Is(e, command.ErrNotFound) || errors.Is(e, gorm.ErrRecordNotFound) {
					continue
				}
				if e != nil {
					return e
				}
				if len(out.Items) == limit {
					next := s.encodeCursor(last)
					out.NextCursor = &next
					return nil
				}
				out.Items = append(out.Items, item)
				last = after
			}
			if len(candidates) < batchSize {
				return nil
			}
		}
	})
	if err != nil {
		return HashtagPage{}, err
	}
	return out, nil
}

var hashtagKinds = [...]string{"", "story", "whisper", "wish"}

func hashtagRank(kind string) int64 {
	for rank, k := range hashtagKinds {
		if kind == k {
			return int64(rank)
		}
	}
	return 0
}
func hashtagKind(rank int64) string {
	if rank < 1 || rank >= int64(len(hashtagKinds)) {
		return ""
	}
	return hashtagKinds[rank]
}

func (s *Service) hashtagItem(ctx context.Context, db *gorm.DB, now time.Time, c entity.ContentHashtag, whisper HashtagWhisperRead) (out HashtagItem, err error) {
	var title, body, label string
	var version int64
	if c.Kind == "whisper" {
		if whisper == nil {
			return out, command.ErrNotFound
		}
		title, body, label, version, err = whisper(ctx, db, now, c.TargetID)
	} else {
		var row PublicContent
		if c.Kind == "wish" {
			row, err = s.ReadInteractionContent(ctx, db, now, c.TargetID)
			out.TaskBoxFields = row.TaskBoxFields
		} else {
			if s.config.MaxStoryBytes <= 0 {
				return out, command.ErrNotFound
			}
			row, err = s.publicStory(contentquery.WithTopicsCapability(ctx, true), db, c.TargetID)
			if err == nil {
				own := row.Topics
				if own == nil {
					own = contentquery.ParsedTopics(row.Body)
				}
				if !contentquery.IncludesTopic(own, c.TagKey) && !contentquery.IncludesTopic(row.InheritedTopics, c.TagKey) {
					return out, command.ErrNotFound
				}
			}
		}
		title, body, label, version = row.Title, row.Body, row.Author.Nickname, row.ContentVersion
		if contentquery.TopicsEnabled(ctx) {
			body = contentquery.TopicDisplay(body, row.Topics)
			if c.Kind == "story" {
				title = contentquery.TopicDisplay(title, row.InheritedTopics)
			} else {
				title = contentquery.TopicDisplay(title, row.Topics)
			}
		}
		if row.NoticeText != "" {
			body = row.NoticeText + " · " + body
		}
	}
	if err != nil {
		return out, err
	}
	if version != c.ContentVersion {
		return out, command.ErrNotFound
	}
	runes := []rune(body)
	return HashtagItem{TaskBoxFields: out.TaskBoxFields, Kind: c.Kind, ID: c.TargetID, Title: title, Summary: string(runes[:min(len(runes), 120)]), AuthorLabel: label, PublishedAt: c.PublishedAt}, nil
}
