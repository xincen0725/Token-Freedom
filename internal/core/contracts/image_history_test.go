package contracts

import (
	"strings"
	"testing"
)

func imageUser(text string, urls ...string) Message {
	content := text
	images := make([]ImageRef, 0, len(urls))
	for _, url := range urls {
		images = append(images, ImageRef{URL: url})
	}
	return Message{Role: RoleUser, Content: &content, Images: images}
}

func imageAssistant(text string) Message {
	content := text
	return Message{Role: RoleAssistant, Content: &content}
}

func TestImageTrimmingCountsUserTurnsFromTheEnd(t *testing.T) {
	messages := []Message{
		imageUser("t1", "data:a"),
		imageAssistant("ok1"),
		imageUser("t2", "data:b"),
		imageAssistant("ok2"),
		imageUser("t3", "data:c"),
		imageAssistant("ok3"),
	}
	out, stats := TrimHistoryImages(messages, 2)
	if stats != (ImageTrimStats{Messages: 6, Cutoff: 2, Dropped: 1, Retained: 2}) {
		t.Fatalf("stats = %+v", stats)
	}
	if len(out[0].Images) != 0 || out[0].Images != nil {
		t.Fatalf("first turn images = %#v, want nil", out[0].Images)
	}
	if !strings.Contains(out[0].Text(), "已按历史上文保留轮次省略") || !strings.HasPrefix(out[0].Text(), "t1") {
		t.Fatalf("first turn content = %q", out[0].Text())
	}
	if len(out[2].Images) != 1 || out[2].Images[0].URL != "data:b" {
		t.Fatalf("second turn images = %#v", out[2].Images)
	}
	if len(out[4].Images) != 1 || out[4].Images[0].URL != "data:c" {
		t.Fatalf("third turn images = %#v", out[4].Images)
	}
}

func TestImageTrimmingLeavesShortHistoriesAlone(t *testing.T) {
	messages := []Message{imageUser("only", "data:a")}
	out, stats := TrimHistoryImages(messages, 2)
	if stats.Cutoff != 0 || stats.Dropped != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	if len(out[0].Images) != 1 || out[0].Images[0].URL != "data:a" {
		t.Fatalf("images = %#v", out[0].Images)
	}
	if out[0].Text() != "only" {
		t.Fatalf("content = %q", out[0].Text())
	}
}

func TestToolResultsDoNotCountAsTurns(t *testing.T) {
	empty := ""
	messages := []Message{
		imageUser("look at this", "data:a"),
		{Role: RoleAssistant, Content: &empty},
		{Role: RoleTool, Content: &empty, ToolCallID: "c1"},
		{Role: RoleTool, Content: &empty, ToolCallID: "c2"},
		imageAssistant("done"),
	}
	out, stats := TrimHistoryImages(messages, 1)
	if stats.Cutoff != 0 || stats.Dropped != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	if len(out[0].Images) != 1 || out[0].Images[0].URL != "data:a" {
		t.Fatalf("images = %#v", out[0].Images)
	}
}

func TestOneSourceIsCappedInsideTheWindow(t *testing.T) {
	messages := []Message{imageUser("go", "file:///a.png", "file:///a.png", "file:///a.png", "file:///a.png", "file:///a.png")}
	out, stats := TrimHistoryImages(messages, 2)
	if stats.Dropped != 2 || stats.Retained != MaxImageVersionsPerSource {
		t.Fatalf("stats = %+v", stats)
	}
	if len(out[0].Images) != MaxImageVersionsPerSource {
		t.Fatalf("images = %d, want %d", len(out[0].Images), MaxImageVersionsPerSource)
	}
}

func TestSourceCapDoesNotApplyOutsideTheWindow(t *testing.T) {
	messages := []Message{
		imageUser("old", "data:same", "data:same", "data:same"),
		imageUser("new", "data:same"),
	}
	out, stats := TrimHistoryImages(messages, 1)
	if stats.Dropped != 3 {
		t.Fatalf("stats = %+v", stats)
	}
	if out[0].Images != nil {
		t.Fatalf("old images = %#v, want nil", out[0].Images)
	}
	if len(out[1].Images) != 1 || out[1].Images[0].URL != "data:same" {
		t.Fatalf("new images = %#v", out[1].Images)
	}
}

func TestZeroRoundsDisablesTheTrimming(t *testing.T) {
	messages := []Message{imageUser("t0", "data:0"), imageUser("t1", "data:1"), imageUser("t2", "data:2")}
	out, stats := TrimHistoryImages(messages, 0)
	if stats.Dropped != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	for index, message := range out {
		if len(message.Images) != 1 {
			t.Fatalf("message %d lost its image", index)
		}
	}
}

func TestOneRoundKeepsOnlyTheLastTurn(t *testing.T) {
	messages := []Message{imageUser("t0", "data:0"), imageUser("t1", "data:1"), imageUser("t2", "data:2")}
	out, stats := TrimHistoryImages(messages, 1)
	if stats.Cutoff != 2 {
		t.Fatalf("cutoff = %d, want 2", stats.Cutoff)
	}
	got := []bool{len(out[0].Images) > 0, len(out[1].Images) > 0, len(out[2].Images) > 0}
	if got[0] || got[1] || !got[2] {
		t.Fatalf("image flags = %v, want [false false true]", got)
	}
}

func TestDroppedNoteIsNotStackedTwice(t *testing.T) {
	messages := []Message{imageUser("t1", "data:a"), imageUser("t2", "data:b"), imageUser("t3", "data:c")}
	once, _ := TrimHistoryImages(messages, 2)
	twice, stats := TrimHistoryImages(once, 2)
	if stats.Dropped != 0 {
		t.Fatalf("second pass stats = %+v", stats)
	}
	if twice[0].Text() != once[0].Text() {
		t.Fatalf("content changed: %q -> %q", once[0].Text(), twice[0].Text())
	}
	if count := strings.Count(twice[0].Text(), "已按历史上文保留轮次省略"); count != 1 {
		t.Fatalf("marker count = %d, want 1", count)
	}
}

func TestMessagesWithoutImagesAreUntouched(t *testing.T) {
	plainContent := "plain"
	plain := Message{Role: RoleUser, Content: &plainContent}
	messages := []Message{plain, imageUser("t2", "data:b"), imageUser("t3", "data:c")}
	out, _ := TrimHistoryImages(messages, 1)
	if out[0].Content != plain.Content {
		t.Fatal("plain message content pointer changed")
	}
	if out[0].Text() != "plain" || len(out[0].Images) != 0 {
		t.Fatalf("plain message changed: %+v", out[0])
	}
}

func TestDroppedImageNoteWhenContentIsEmpty(t *testing.T) {
	empty := ""
	messages := []Message{
		{Role: RoleUser, Content: &empty, Images: []ImageRef{{URL: "data:a"}}},
		{Role: RoleUser, Content: &empty},
		{Role: RoleUser, Content: &empty},
	}
	out, stats := TrimHistoryImages(messages, 2)
	if stats.Dropped != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	if out[0].Text() != "[此处原有 1 张图片，已按历史上文保留轮次省略]" {
		t.Fatalf("content = %q", out[0].Text())
	}
	// Input messages are not mutated.
	if len(messages[0].Images) != 1 || messages[0].Text() != "" {
		t.Fatalf("input mutated: %+v", messages[0])
	}
}
