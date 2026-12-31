// Package searchprefetch ports legacy core/search_prefetch.py: gateway-side
// search prefetch before the model is asked anything.
//
// Three deliberate choices: trigger by wording (cheap, inspectable, stable —
// not a model call); the result goes after the user's message, never into the
// system prompt (stable prefix stays cacheable); failing to search never fails
// the turn (returns nil and the caller sends the request unchanged).
package searchprefetch

import (
	"fmt"
	"log"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/search"
	"github.com/xincen0725/token-freedom/internal/providers/tavily"
)

// Limits.
const (
	MinQueryChars  = 4
	MaxHits        = 5
	MaxCharsPerHit = 1200
	MaxQueryChars  = 400
)

// SearchFunc is the injectable backend: query + max results -> response.
type SearchFunc func(query string, maxResults int) (search.Response, error)

var freshnessPatterns = compileAll(
	`最新|最近的|近期|最近|现在|目前|当前`,
	`今天|昨天|前天|本周|这周|上周|本月|这个月|上个月|今年|去年`,
	`\d{4}\s*年|\d{1,2}\s*月\s*\d{1,2}\s*日`,
	`新闻|消息|动态|进展|发布|上线|更新|版本|涨价|降价|价格|多少钱|股价|汇率`,
	`天气|气温|航班|车次|比分|赛程|票房|排行|榜单`,
	`谁是|谁在|谁当|现任|新任|离职|上任|换届`,
	`latest|newest|recent|current|now|today|yesterday|this week|this month`,
	`news|release|released|announce|announced|update|updated|version|price|pricing`,
	`who is|who are|who won|score|weather|stock|exchange rate`,
)

var metaPatterns = compileAll(
	`怎么(实现|写|做|用|配置|接入)|如何(实现|写|做|用|配置|接入)`,
	`代码|源码|报错|异常|编译|单元测试|重构|函数|类|接口`,
	`实现原理|原理|机制|区别|对比|是什么|定义|概念`,
	`how to (implement|write|build|configure|use)|source code|stack trace`,
	`what is|difference between|explain`,
)

func compileAll(patterns ...string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		out = append(out, regexp.MustCompile("(?i)"+pattern))
	}
	return out
}

var (
	reUserQuery     = regexp.MustCompile(`(?is)<user_query>(.*?)</user_query\s*>`)
	reLeftoverTag   = regexp.MustCompile(`(?i)</?[A-Za-z][\w:.-]*(?:\s[^<>]*)?/?>`)
	reOpenReminder  = regexp.MustCompile(`(?i)<system-reminder\b[^>]*>`)
	reCloseReminder = regexp.MustCompile(`(?i)</system-reminder\s*>`)
)

func runeLen(text string) int { return utf8.RuneCountInString(text) }

func headRunes(text string, count int) string {
	runes := []rune(text)
	if len(runes) <= count {
		return text
	}
	return string(runes[:count])
}

func collapseSpaces(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// peelInnermostReminders removes every innermost <system-reminder> block
// (case-insensitive, DOTALL) in one pass, mirroring legacy
// _INNERMOST_BLOCK_RE.sub(" ", text): an opening tag matches only when no
// other opening tag occurs before its closing tag.
func peelInnermostReminders(text string) string {
	var out strings.Builder
	cursor := 0
	searchPos := 0
	for {
		locs := reOpenReminder.FindAllStringIndex(text[searchPos:], -1)
		if len(locs) == 0 {
			break
		}
		matchedThis := false
		for _, rel := range locs {
			openStart, openEnd := searchPos+rel[0], searchPos+rel[1]
			closeLoc := reCloseReminder.FindStringIndex(text[openEnd:])
			if closeLoc == nil {
				continue
			}
			closeStart, closeEnd := openEnd+closeLoc[0], openEnd+closeLoc[1]
			if reOpenReminder.FindStringIndex(text[openEnd:closeStart]) != nil {
				continue
			}
			out.WriteString(text[cursor:openStart])
			out.WriteString(" ")
			cursor = closeEnd
			searchPos = closeEnd
			matchedThis = true
			break
		}
		if !matchedThis {
			break
		}
	}
	out.WriteString(text[cursor:])
	return out.String()
}

// StripInjected reduces a user turn to the words a human actually typed:
// a <user_query> tag wins outright; nested <system-reminder> blocks are peeled
// innermost-first; leftover markup is dropped; whitespace collapses.
func StripInjected(text string) string {
	if match := reUserQuery.FindStringSubmatch(text); match != nil {
		return collapseSpaces(reLeftoverTag.ReplaceAllString(match[1], " "))
	}
	cleaned := text
	for iteration := 0; iteration < 8; iteration++ {
		reduced := peelInnermostReminders(cleaned)
		if reduced == cleaned {
			break
		}
		cleaned = reduced
	}
	if cut := strings.Index(strings.ToLower(cleaned), "<system-reminder"); cut >= 0 {
		cleaned = cleaned[:cut]
	}
	return collapseSpaces(reLeftoverTag.ReplaceAllString(cleaned, " "))
}

// LastUserText is the most recent user message flattened and stripped of
// client wrappers. Earlier turns are context and never inspected.
func LastUserText(messages []contracts.Message) string {
	for index := len(messages) - 1; index >= 0; index-- {
		message := messages[index]
		if message.Role != contracts.RoleUser {
			continue
		}
		return StripInjected(message.Text())
	}
	return ""
}

// ShouldSearch reports whether this user message needs fresh information and
// why. Meta questions win over freshness words.
func ShouldSearch(text string) (bool, string) {
	cleaned := strings.TrimSpace(text)
	if runeLen(cleaned) < MinQueryChars {
		return false, "too short"
	}
	for _, pattern := range metaPatterns {
		if pattern.MatchString(cleaned) {
			return false, "meta: " + headRunes(pattern.String(), 24)
		}
	}
	for _, pattern := range freshnessPatterns {
		if pattern.MatchString(cleaned) {
			return true, "freshness: " + headRunes(pattern.String(), 24)
		}
	}
	return false, "no freshness cue"
}

// trimText cuts body to limit runes on a nearby sentence boundary, appending
// an ellipsis when no boundary is close.
func trimText(text string, limit int) string {
	body := strings.TrimSpace(text)
	runes := []rune(body)
	if len(runes) <= limit {
		return body
	}
	window := runes[:limit+1]
	for _, mark := range []string{"。", "！", "？", ". ", "! ", "? ", "\n"} {
		windowText := string(window)
		cut := strings.LastIndex(windowText, mark)
		if cut < 0 {
			continue
		}
		cutRunes := utf8.RuneCountInString(windowText[:cut])
		if cutRunes >= limit/2 {
			keep := cutRunes + utf8.RuneCountInString(mark)
			return strings.TrimRight(string(window[:keep]), " \t\r\n")
		}
	}
	return strings.TrimRight(string(runes[:limit]), " \t\r\n") + "…"
}

// BuildBlock renders the hits as the context block that rides after the user
// message. The header states provenance and the query explicitly.
func BuildBlock(query string, results []search.ResultItem) string {
	rows := []string{}
	for index, hit := range results {
		if index >= MaxHits {
			break
		}
		title := strings.TrimSpace(hit.Title)
		if title == "" {
			title = "(无标题)"
		}
		url := strings.TrimSpace(hit.URL)
		content := ""
		if hit.Content != nil {
			content = trimText(*hit.Content, MaxCharsPerHit)
		}
		stamp := ""
		if hit.PublishedDate != nil {
			stamp = strings.TrimSpace(*hit.PublishedDate)
		}
		line := fmt.Sprintf("[%d] %s", index+1, title)
		if stamp != "" {
			line += "（" + stamp + "）"
		}
		if url != "" {
			line += "\n" + url
		}
		if content != "" {
			line += "\n" + content
		}
		rows = append(rows, line)
	}
	if len(rows) == 0 {
		return ""
	}
	return "以下是网关在你提问后实时联网检索到的结果，检索词：" + query + "\n" +
		"请优先依据这些结果回答；与结果冲突时以结果为准，结果未覆盖的部分再依靠你自己的知识，并说明哪部分来自检索。\n\n" +
		strings.Join(rows, "\n\n")
}

// PrefetchResult is what to attach and why.
type PrefetchResult struct {
	Query  string
	Text   string
	Hits   int
	Reason string
}

func defaultSearch(query string, maxResults int) (search.Response, error) {
	return tavily.Search(query, tavily.Options{MaxResults: maxResults})
}

// Prefetch searches for text when it needs fresh information. It returns nil
// when no search was warranted or the search failed: a search outage must not
// become a chat outage.
func Prefetch(text string, searchFn SearchFunc, maxResults int) *PrefetchResult {
	verdict, reason := ShouldSearch(text)
	if !verdict {
		return nil
	}
	if maxResults <= 0 {
		maxResults = MaxHits
	}
	query := strings.TrimSpace(text)
	if runeLen(query) > MaxQueryChars {
		query = strings.TrimRight(string([]rune(query)[:MaxQueryChars]), " \t\r\n")
		log.Printf("search prefetch: query cut to %d chars (was %d)", runeLen(query), runeLen(text))
	}
	if searchFn == nil {
		searchFn = defaultSearch
	}
	response, err := searchFn(query, maxResults)
	if err != nil {
		log.Printf("search prefetch failed: %v", err)
		return nil
	}
	block := BuildBlock(query, response.Results)
	if block == "" {
		return nil
	}
	log.Printf("search prefetch: %d hit(s) for %q (%s)", len(response.Results), headRunes(query, 60), reason)
	return &PrefetchResult{Query: query, Text: block, Hits: len(response.Results), Reason: reason}
}
