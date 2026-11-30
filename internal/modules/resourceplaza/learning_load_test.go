package resourceplaza_test

import (
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

// exerciseLearningLoad 用隔离样本核对教师去重、分类与开课交集、票数聚合的查询计划和真实 HTTP 延迟。
func exerciseLearningLoad(t *testing.T, db *gorm.DB, call resourceCall, student, staff, college, course, teacher, offering string) {
	t.Helper()
	linked := func(sql string, args ...any) {
		t.Helper()
		if err := db.Exec(sql, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	linked(`INSERT INTO public.learning_teachers(id,name,college_id,enabled,version)
        SELECT md5('教师'||n)::uuid,'模拟教师'||n,?,true,1 FROM generate_series(1,1000) n`, college)
	linked(`INSERT INTO public.learning_courses(id,name,type,enabled,version)
        SELECT md5('课程'||n)::uuid,'模拟课程'||n,'professional_required',true,1 FROM generate_series(1,1000) n`)
	linked(`INSERT INTO public.learning_offerings(id,teacher_id,course_id,enabled,version)
        SELECT md5('班'||n||':'||s)::uuid,md5('教师'||(1+(n+s-1)%1000))::uuid,md5('课程'||n)::uuid,true,1
        FROM generate_series(1,1000) n CROSS JOIN generate_series(0,1) s`)
	linked(`INSERT INTO public.resource_materials(id,title,description,category_id,course_id,offering_id,kind,download_cipher,
        status,version,content_version,published_at,created_at,updated_at)
        SELECT md5('试卷'||n)::uuid,'模拟期末卷'||n,'样例',c.id,
          CASE WHEN n%100=0 THEN ?::uuid ELSE md5('课程'||(1+(n%1000)))::uuid END,
          CASE WHEN n%100=0 THEN ?::uuid ELSE md5('班'||(1+(n%1000))||':0')::uuid END,
          'final_exam','{}','published',1,1,now(),now(),now()
        FROM generate_series(1,10000) n CROSS JOIN public.resource_categories c WHERE c.is_course`, course, offering)
	linked(`INSERT INTO public.accounts(id,nickname) SELECT md5('评价学生'||n)::uuid,'模拟学生' FROM generate_series(1,500) n`)
	linked(`INSERT INTO public.learning_style_votes(offering_id,account_id,style,version)
        SELECT ?,md5('评价学生'||n)::uuid,'strict',1 FROM generate_series(1,500) n`, offering)
	disabled := call("PUT", "/admin/learning/colleges/"+college, staff, "disable-college-load", map[string]any{
		"expected_version": 1, "enabled": false, "name": "信息学院",
	}, 409).BlockingReferences
	if disabled == nil || disabled.Total != 1001 || len(disabled.Items) != 20 {
		t.Fatalf("大批阻断引用应返回全部总数和有界列表：%+v", disabled)
	}
	for i, item := range disabled.Items {
		if item.Kind != "teachers" || (i > 0 && item.ID <= disabled.Items[i-1].ID) {
			t.Fatal("阻断引用未按类型和 ID 稳定排序", disabled.Items)
		}
	}
	for _, table := range []string{"learning_courses", "learning_teachers", "learning_offerings", "resource_materials", "learning_style_votes", "accounts"} {
		linked("ANALYZE public." + table)
	}
	plans := []struct {
		name, query string
		args        []any
	}{
		{"按教师查课", `SELECT c.id FROM public.learning_courses c WHERE c.type='professional_required'
             AND EXISTS (SELECT 1 FROM public.learning_offerings o WHERE o.course_id=c.id AND o.teacher_id=?) ORDER BY c.id LIMIT 20`, []any{teacher}},
		{"按开课查卷", `SELECT id FROM public.resource_materials WHERE offering_id=? AND kind='final_exam' AND status='published'
             AND NOT content_blocked AND NOT privacy_blocked ORDER BY created_at DESC,id DESC LIMIT 20`, []any{offering}},
		{"风格统计", `SELECT v.style,count(*) FROM public.learning_style_votes v JOIN public.accounts a ON a.id=v.account_id
             WHERE v.offering_id=? AND a.lifecycle='active' AND v.style IS NOT NULL GROUP BY v.style`, []any{offering}},
	}
	for _, p := range plans {
		var lines []string
		if err := db.Raw("EXPLAIN (ANALYZE, BUFFERS) "+p.query, p.args...).Scan(&lines).Error; err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			if strings.Contains(line, "Index") || strings.Contains(line, "Execution Time") || strings.Contains(line, "Seq Scan") {
				t.Logf("%s: %s", p.name, strings.TrimSpace(line))
			}
		}
	}
	paths := []struct{ name, path, actor string }{
		{"课程与教师名组合", "/learning/courses?q=" + url.QueryEscape("模拟教师10") + "&type=professional_required&limit=20", student},
		{"后台按教师查课", "/admin/learning/courses?teacher_id=" + teacher + "&type=professional_required&page=1&limit=20", staff},
		{"开课期末卷", "/resources?offering_id=" + offering + "&course_id=" + course + "&kind=final_exam&limit=20", student},
		{"课程详情含风格计数", "/learning/courses/" + course, student},
	}
	for _, p := range paths {
		samples := make([]time.Duration, 100)
		for i := range samples {
			start := time.Now()
			call("GET", p.path, p.actor, "", nil, 200)
			samples[i] = time.Since(start)
		}
		slices.Sort(samples)
		t.Logf("隔离 PG/HTTP · 增加 1000 课、1000 教师、2000 开课、10000 资料、500 票 · %s · 单并发 n=100 P95=%s", p.name, samples[94])
	}
}
