package identity

import "testing"

func TestInitialNickname(t *testing.T) {
	for n, want := range map[int64]string{0: "小鲤鱼00000000", 123: "小鲤鱼00000123", 99999999: "小鲤鱼99999999"} {
		if initialNickname(n) != want {
			t.Fatalf("昵称未保留八位数字，输入%d", n)
		}
	}
}
