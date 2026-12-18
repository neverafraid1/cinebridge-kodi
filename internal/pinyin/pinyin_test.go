package pinyin

import (
	"strings"
	"testing"
)

func TestSearchTokensCoversInitialsFullPolyphonesAndSegments(t *testing.T) {
	cases := []struct {
		input string
		wants []string
	}{
		{"星际穿越", []string{"xjcy", "xingjichuanyue"}},
		{"疯狂动物城2", []string{"fkdwc2", "fkdwc", "fengkuangdongwucheng2"}},
		{"重庆森林", []string{"cqsl", "zqsl", "chongqingsenlin", "zhongqingsenlin"}},
		{"阿甘正传", []string{"agzz", "agzc", "aganzhengzhuan"}},
		{"绿皮书", []string{"lps", "lvpishu", "lupishu"}},
		{"克里斯托弗·诺兰", []string{"klstfnl", "klstf", "nl", "nuolan"}},
		{"周星驰", []string{"zxc", "zhouxingchi"}},
		{"梁朝伟", []string{"lcw", "liangchaowei"}},
		{"無間道", []string{"wjd", "wujiandao"}},
	}
	for _, tc := range cases {
		got := SearchTokens(tc.input)
		fields := " " + got + " "
		for _, want := range tc.wants {
			if !strings.Contains(fields, " "+want+" ") {
				t.Fatalf("SearchTokens(%q) = %q, missing token %q", tc.input, got, want)
			}
		}
	}
	if got := SearchTokens("Interstellar 2014"); got != "" {
		t.Fatalf("expected empty tokens for non-CJK title, got %q", got)
	}
}

func BenchmarkSearchTokens(b *testing.B) {
	inputs := []string{"星际穿越", "重庆森林", "克里斯托弗·诺兰", "Interstellar", "疯狂动物城 2"}
	// Warm once
	_ = SearchTokens(inputs[0])
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = SearchTokens(inputs[i%len(inputs)])
	}
}
