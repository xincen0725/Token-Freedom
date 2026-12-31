package searchprefetch

import (
	"errors"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/search"
)

func hit(title, url, content, published string) search.ResultItem {
	item := search.ResultItem{Title: title, URL: url, Content: &content}
	if published != "" {
		item.PublishedDate = &published
	}
	return item
}

func streamResult(items ...search.ResultItem) search.Response {
	return search.Response{Object: search.ObjectSearch, Results: items}
}

func TestFreshnessQuestionsTriggerSearch(t *testing.T) {
	for _, text := range []string{
		"今天北京天气怎么样", "最新的 Python 版本是多少", "2026年12月有什么新政策",
		"英伟达股价现在多少", "latest news about AI", "who is the current CEO of OpenAI",
	} {
		verdict, reason := ShouldSearch(text)
		if !verdict || reason == "" {
			t.Errorf("should_search(%q) = %v %q", text, verdict, reason)
		}
	}
}

func TestMetaQuestionsDoNotTrigger(t *testing.T) {
	for _, text := range []string{
		"怎么实现 web_search 工具", "asyncio 的实现原理是什么", "帮我重构这段代码",
		"how to implement a search tool", "what is the difference between a and b",
	} {
		if verdict, reason := ShouldSearch(text); verdict {
			t.Errorf("meta question triggered: %q (%s)", text, reason)
		}
	}
}

func TestShortMessageIsNotSearched(t *testing.T) {
	verdict, reason := ShouldSearch("你好")
	if verdict || reason != "too short" {
		t.Fatalf("short message = %v %q", verdict, reason)
	}
}

func TestBlockNamesProvenanceAndQuery(t *testing.T) {
	block := BuildBlock("今天天气", []search.ResultItem{
		hit("标题一", "", "正文一", "2026-12-13"),
		hit("标题二", "https://example.test/b", "正文二", ""),
	})
	for _, want := range []string{"检索词：今天天气", "标题一", "https://example.test/b", "2026-12-13"} {
		if !strings.Contains(block, want) {
			t.Errorf("block missing %q:\n%s", want, block)
		}
	}
}

func TestOnlyLastUserMessageIsInspected(t *testing.T) {
	old, reply, latest := "今天的新闻", "好的", "帮我看看这个函数"
	messages := []contracts.Message{
		{Role: contracts.RoleUser, Content: &old},
		{Role: contracts.RoleAssistant, Content: &reply},
		{Role: contracts.RoleUser, Content: &latest},
	}
	if got := LastUserText(messages); got != latest {
		t.Fatalf("last user text = %q", got)
	}
}

func TestPrefetchFailureAndNoHits(t *testing.T) {
	failing := func(string, int) (search.Response, error) { return search.Response{}, errors.New("upstream down") }
	if result := Prefetch("今天北京天气怎么样", failing, 5); result != nil {
		t.Fatal("failure must not raise or return a result")
	}
	empty := func(string, int) (search.Response, error) { return streamResult(), nil }
	if result := Prefetch("今天北京天气怎么样", empty, 5); result != nil {
		t.Fatal("empty results must not inject a header")
	}
}

func TestContentCappedPerHit(t *testing.T) {
	long := strings.Repeat("字", MaxCharsPerHit*3)
	block := BuildBlock("今天天气怎么样", []search.ResultItem{hit("", "https://e.test", long, "")})
	if runeLen(block) >= MaxCharsPerHit*2 {
		t.Fatalf("block too long: %d", runeLen(block))
	}
	if !strings.Contains(block, "(无标题)") {
		t.Fatal("title fallback missing")
	}
}

func TestClientWrappersAreStripped(t *testing.T) {
	reminder := "<system-reminder data-role=\"user-context\">\n<current-expert>当前会话已选择 Expert</current-expert>\n</system-reminder>\n"
	userText := func(content string) []contracts.Message {
		return []contracts.Message{{Role: contracts.RoleUser, Content: &content}}
	}
	if got := LastUserText(userText(reminder)); got != "" {
		t.Fatalf("reminder only = %q", got)
	}
	if verdict, _ := ShouldSearch(LastUserText(userText(reminder))); verdict {
		t.Fatal("reminder only must not search")
	}
	withQuestion := reminder + "最新的 Python 版本是多少"
	if got := LastUserText(userText(withQuestion)); got != "最新的 Python 版本是多少" {
		t.Fatalf("with question = %q", got)
	}
	if verdict, _ := ShouldSearch(LastUserText(userText(reminder))); verdict {
		t.Fatal("wrapper tail must not trigger search")
	}
	unterminated := "<system-reminder data-role=\"x\">当前会话"
	if got := LastUserText(userText(unterminated)); got != "" {
		t.Fatalf("unterminated wrapper = %q", got)
	}
}

func TestNestedWrappersPeeledCompletely(t *testing.T) {
	nested := "<system-reminder data-role=\"user-context\">\n<current-expert>\n当前会话已选择 Expert\n</current-expert>\n" +
		"<system-reminder data-role=\"tool-hint\">\nOutput truncated\n</system-reminder>\n</system-reminder>"
	content := nested
	messages := []contracts.Message{{Role: contracts.RoleUser, Content: &content}}
	if got := StripInjected(nested); got != "" {
		t.Fatalf("nested wrappers left %q", got)
	}
	if verdict, _ := ShouldSearch(LastUserText(messages)); verdict {
		t.Fatal("nested wrapper triggered search")
	}
}

func TestUserQueryTagWins(t *testing.T) {
	message := "<system-reminder data-role=\"message-queue\">\n<user_query>等会记得把会话中的任务计划任务列表给清理一下。</user_query>" +
		"Address this before completing your current task. </system-reminder>"
	text := StripInjected(message)
	if text != "等会记得把会话中的任务计划任务列表给清理一下。" {
		t.Fatalf("user_query text = %q", text)
	}
	if verdict, _ := ShouldSearch(text); verdict {
		t.Fatal("cleaning question should not trigger search")
	}
	news := "<system-reminder data-role=\"message-queue\">\n<user_query>最新的 Python 版本是多少</user_query>" +
		"Address this before completing your current task. </system-reminder>"
	newsText := StripInjected(news)
	if newsText != "最新的 Python 版本是多少" {
		t.Fatalf("user_query news = %q", newsText)
	}
	if verdict, _ := ShouldSearch(newsText); !verdict {
		t.Fatal("news question must trigger search")
	}
}

func TestOverlongTurnIsCutBeforeEngine(t *testing.T) {
	seen := ""
	fake := func(query string, maxResults int) (search.Response, error) {
		seen = query
		return streamResult(), nil
	}
	long := "最新的进展" + strings.Repeat("背景资料", 500)
	if runeLen(long) <= MaxQueryChars {
		t.Fatal("fixture not long enough")
	}
	Prefetch(long, fake, 5)
	if runeLen(seen) > MaxQueryChars {
		t.Fatalf("query length = %d, want <= %d", runeLen(seen), MaxQueryChars)
	}
}

func TestPrefetchBuildsResult(t *testing.T) {
	calls := 0
	fake := func(query string, maxResults int) (search.Response, error) {
		calls++
		if maxResults != MaxHits {
			t.Errorf("maxResults = %d", maxResults)
		}
		return streamResult(hit("新版本发布", "https://e.test/a", "正文", "2026-12-31")), nil
	}
	result := Prefetch("最新的 Python 版本是多少", fake, 0)
	if result == nil || result.Hits != 1 || !strings.Contains(result.Text, "检索词：最新的 Python 版本是多少") {
		t.Fatalf("result = %+v", result)
	}
	if result.Query != "最新的 Python 版本是多少" || result.Reason == "" {
		t.Fatalf("metadata = %+v", result)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
	if none := Prefetch("1 + 1 = 2", fake, 0); none != nil {
		t.Fatal("ordinary text triggered prefetch")
	}
}

func TestTrimTextSentenceBoundary(t *testing.T) {
	if got := trimText("第一句。第二句很长很长", 6); got != "第一句。" {
		t.Fatalf("trim = %q", got)
	}
	if got := trimText("abcdefghijklmnop", 5); !strings.HasSuffix(got, "…") || runeLen(got) != 6 {
		t.Fatalf("hard trim = %q", got)
	}
}
