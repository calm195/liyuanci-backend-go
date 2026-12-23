package contentreview

import (
	"testing"
	"time"
)

func TestProgress(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		status           string
		age              time.Duration
		media, attention bool
		want             string
	}{
		{"pending", 0, false, false, "processing"},
		{"pending", 5*time.Minute - time.Second, true, false, "media_pending"},
		{"pending", 5 * time.Minute, true, false, "delayed"},
		{"pending", 0, false, true, "delayed"},
		{"human_required", time.Hour, true, true, "human_required"},
		{"approved", time.Hour, true, true, ""},
	} {
		if got := Progress(tc.status, now.Add(-tc.age), now, tc.media, tc.attention); got != tc.want {
			t.Errorf("%+v: %q", tc, got)
		}
	}
}
