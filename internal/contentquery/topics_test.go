package contentquery

import (
	"slices"
	"testing"
)

func TestVersionTopics(t *testing.T) {
	v, e := normalizeTopics(VersionTopics{Topics: []string{"＃ＡＩ", "#ai", "#𠀀_①"}, TitleTopics: []string{"#AI"}})
	if e != nil || !slices.Equal(v.Topics, []string{"＃ＡＩ", "#𠀀_①"}) || !slices.Equal(v.TitleTopics, []string{"＃ＡＩ"}) {
		t.Fatal(v, e)
	}
	for _, input := range []VersionTopics{{Topics: []string{"#两 项"}}, {Topics: []string{"##重复"}}, {Topics: []string{}, TitleTopics: []string{"#额外"}}, {TitleTopics: []string{}}, {Topics: []string{"没有井号"}}} {
		if _, e := normalizeTopics(input); e == nil {
			t.Fatal("接受了无效话题", input)
		}
	}
	absent, e := normalizeTopics(VersionTopics{})
	if e != nil || absent.Topics != nil {
		t.Fatal(absent, e)
	}
	empty, e := normalizeTopics(VersionTopics{Topics: []string{}})
	if e != nil || empty.Topics == nil {
		t.Fatal(empty, e)
	}
	if s := TopicDisplay("相约#图书馆 自习。\n#读书、＃ＡＩ", nil); s != "相约图书馆 自习。" {
		t.Fatal(s)
	}
	if s := TopicDisplay("#校园联调、#共读 一起去图书馆", nil); s != "一起去图书馆" {
		t.Fatal(s)
	}
	if s := TopicDisplay("第一段\n#校园联调\n第二段。#读书，#AI", nil); s != "第一段\n第二段。" {
		t.Fatal(s)
	}
	text := "#普通 自习。 #AI"
	if got := TopicDisplay(text, []string{"＃ＡＩ"}); got != "#普通 自习。" {
		t.Fatal(got)
	}
	if got := TopicDisplay(text, []string{}); got != text {
		t.Fatal(got)
	}
}
