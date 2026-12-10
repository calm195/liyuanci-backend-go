package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/calm195/liyuanci-backend-go/internal/execution/command"
)

func previewRevision(value string) (string, bool) {
	revision := strings.TrimPrefix(value, "sha256:")
	decoded, err := hex.DecodeString(revision)
	return revision, err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == revision
}

func validatePreviewQuery(c *gin.Context, variant string, supported bool) bool {
	query := c.Request.URL.Query()
	metadata, requested := query["metadata"]
	revision, pinned := query["preview_revision"]
	if (requested || pinned) && (!supported || variant != "preview" || requested && pinned ||
		requested && (len(metadata) != 1 || metadata[0] != "1") || pinned && len(revision) != 1) {
		adminError(c, command.ErrInvalid)
		return false
	}
	if pinned {
		if parsed, ok := previewRevision(revision[0]); !ok || parsed != revision[0] {
			adminError(c, command.ErrInvalid)
			return false
		}
	}
	return true
}

func replyImageRevision(c *gin.Context, stored string, err error) {
	if err != nil {
		adminError(c, err)
		return
	}
	revision, ok := previewRevision(stored)
	if !ok {
		adminError(c, command.ErrUnavailable)
		return
	}
	adminResult(c, http.StatusOK, gin.H{"revision": revision})
}

func replyImageBytes(c *gin.Context, data []byte) {
	if revision := c.Query("preview_revision"); revision != "" {
		digest := sha256.Sum256(data)
		if hex.EncodeToString(digest[:]) != revision {
			adminError(c, command.ErrConflict)
			return
		}
	}
	c.Data(http.StatusOK, http.DetectContentType(data), data)
}
