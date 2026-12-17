package imageinput

import (
	"regexp"
	"strings"

	"github.com/google/uuid"
)

var studentStagingKey = regexp.MustCompile(`^media-staging/[0-9a-f]{64}$`)

// IsAccountObjectKey 严格隔离注销清单和管理端素材，兼容旧的私有密文图片。
func IsAccountObjectKey(domain, key string) bool {
	var id string
	switch domain {
	case "staging":
		return studentStagingKey.MatchString(key)
	case "student_card":
		id = key
	case "avatar":
		id = strings.TrimSuffix(strings.TrimPrefix(key, "avatars/"), ".png")
		if key != "avatars/"+id+".png" {
			return false
		}
	case "wish", "whisper":
		if IsContentObjectKey(domain, key) {
			return true
		}
		id = strings.TrimPrefix(key, domain+"-images/")
		if key != domain+"-images/"+id {
			return false
		}
	default:
		return false
	}
	value, err := uuid.Parse(id)
	return err == nil && value != uuid.Nil && value.String() == id
}
