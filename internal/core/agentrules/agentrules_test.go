package agentrules

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/prompt"
)

func textMessage(role contracts.Role, text string) contracts.Message {
	content := text
	return contracts.Message{Role: role, Content: &content}
}

func TestShippedAssetStructure(t *testing.T) {
	rules, err := LoadFile("agent_rules.json")
	if err != nil {
		t.Fatalf("load shipped asset: %v", err)
	}
	got := make([]string, 0, len(rules.Categories))
	for _, category := range rules.Categories {
		got = append(got, category.ID)
	}
	want := "using_tools,acting_with_care,doing_tasks,context_hygiene"
	if strings.Join(got, ",") != want {
		t.Fatalf("categories = %v, want %s", got, want)
	}
	if len(rules.Rules) != 30 {
		t.Fatalf("rules = %d, want 30", len(rules.Rules))
	}
	for _, category := range rules.Categories {
		if len(rules.ByCategory(category.ID)) == 0 {
			t.Errorf("category %s has no rules", category.ID)
		}
	}
}

func TestLoadRejectsOrphanedRuleAndDuplicateIDs(t *testing.T) {
	valid := map[string]any{
		"version": "1",
		"categories": []any{
			map[string]any{"id": "a", "title": "A", "source": "s"},
		},
		"rules": []any{
			map[string]any{"id": "r1", "category": "a", "text": "do x", "evidence": "quote"},
		},
	}
	if _, err := Load(valid); err != nil {
		t.Fatalf("valid asset rejected: %v", err)
	}

	orphan := map[string]any{
		"categories": valid["categories"],
		"rules": []any{
			map[string]any{"id": "r1", "category": "nope", "text": "do x", "evidence": "q"},
		},
	}
	if _, err := Load(orphan); err == nil || !strings.Contains(err.Error(), "unknown category") {
		t.Fatalf("orphan error = %v", err)
	}

	duplicate := map[string]any{
		"categories": valid["categories"],
		"rules": []any{
			map[string]any{"id": "r1", "category": "a", "text": "do x", "evidence": "q"},
			map[string]any{"id": "r1", "category": "a", "text": "do y", "evidence": "q"},
		},
	}
	if _, err := Load(duplicate); err == nil || !strings.Contains(err.Error(), "duplicate rule id") {
		t.Fatalf("duplicate error = %v", err)
	}

	if _, err := Load([]any{}); err == nil {
		t.Fatal("non-mapping payload accepted")
	}
}

func TestRenderKeepsShapeAndSkipsEmptyCategories(t *testing.T) {
	rules, err := LoadFile("agent_rules.json")
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := Render(rules, "using_tools")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rendered, "# Using tools\n - ") {
		t.Fatalf("rendered = %q", rendered)
	}
	if lines := strings.Split(rendered, "\n"); len(lines) != 5 {
		t.Fatalf("using_tools lines = %d, want 5", len(lines))
	}
	if _, err := Render(rules, "nope"); err == nil || !strings.Contains(err.Error(), "unknown category") {
		t.Fatalf("unknown category error = %v", err)
	}

	withEmpty := rules
	withEmpty.Categories = append(append([]RuleCategory{}, rules.Categories...), RuleCategory{ID: "empty", Title: "Empty", Source: "none"})
	all, err := Render(withEmpty, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(all, "# Empty") {
		t.Fatal("empty category heading rendered")
	}
}

func TestDefaultTextIsPlatformNeutral(t *testing.T) {
	text := DefaultText()
	if text == "" {
		t.Fatal("embedded rules asset missing")
	}
	if !strings.HasPrefix(text, "# Using tools\n - ") {
		t.Fatalf("default text prefix = %q", text[:40])
	}
	if text != DefaultText() {
		t.Fatal("default text not cached")
	}
	if got := strings.Count(text, "\n - "); got != 30 {
		t.Fatalf("bullets = %d, want 30", got)
	}
	if !strings.Contains(text, "Measure twice, cut once") {
		t.Fatal("expected rule missing")
	}
	for _, banned := range []string{"PowerShell", "CLAUDE.md", "/help", "anthropics", "TaskCreate", "Glob", "Grep", "Bash"} {
		if strings.Contains(text, banned) {
			t.Errorf("rendered rules leak platform token %q", banned)
		}
	}
}

func TestAppliesSwitchAndPlatformScope(t *testing.T) {
	if Applies(false, nil, "orca") {
		t.Fatal("disabled switch must not apply")
	}
	if !Applies(true, nil, "orca") {
		t.Fatal("empty platform list must mean every platform")
	}
	if !Applies(true, []string{"", "orca"}, "orca") {
		t.Fatal("blank platform entries must be ignored")
	}
	if Applies(true, []string{"orca"}, "qoder") {
		t.Fatal("unlisted platform must not match")
	}
	if !Applies(true, []string{"orca"}, "orca") {
		t.Fatal("listed platform must match")
	}
}

func TestInjectPlacesRulesAtHeadOfSystemText(t *testing.T) {
	const rules = "# Using tools\n - Use a purpose-built tool whenever one fits."

	userOnly := contracts.CanonicalRequest{Model: "m", Messages: []contracts.Message{textMessage(contracts.RoleUser, "hello")}}
	out := Inject(userOnly, rules)
	if len(out.Messages) != 2 || out.Messages[0].Role != contracts.RoleSystem || out.Messages[0].Text() != rules {
		t.Fatalf("user-only inject = %+v", out.Messages)
	}
	if len(userOnly.Messages) != 1 {
		t.Fatal("input was mutated")
	}

	withClient := contracts.CanonicalRequest{Model: "m", Messages: []contracts.Message{
		textMessage(contracts.RoleSystem, "You are a client prompt."),
		textMessage(contracts.RoleUser, "hello"),
	}}
	merged := Inject(withClient, rules)
	if len(merged.Messages) != 2 || merged.Messages[0].Text() != rules+"\n\nYou are a client prompt." {
		t.Fatalf("merged = %+v", merged.Messages)
	}

	twoSystems := contracts.CanonicalRequest{Model: "m", Messages: []contracts.Message{
		textMessage(contracts.RoleSystem, "client one"),
		textMessage(contracts.RoleSystem, "client two"),
		textMessage(contracts.RoleUser, "hello"),
	}}
	collapsed := Inject(twoSystems, rules)
	systems := []contracts.Message{}
	for _, message := range collapsed.Messages {
		if message.Role == contracts.RoleSystem {
			systems = append(systems, message)
		}
	}
	if len(systems) != 1 || !strings.Contains(systems[0].Text(), "client one") || !strings.Contains(systems[0].Text(), "client two") {
		t.Fatalf("systems = %+v", systems)
	}
}

func TestInjectPreservesToolTurnsOrderAndIDs(t *testing.T) {
	request := contracts.CanonicalRequest{Model: "m", Messages: []contracts.Message{
		textMessage(contracts.RoleUser, "run it"),
		{
			Role: contracts.RoleAssistant,
			ToolCalls: []contracts.ToolCall{{
				ID: "call_1", Type: "function",
				Function: contracts.FunctionCall{Name: "Read", Arguments: "{}"},
			}},
		},
		{Role: contracts.RoleTool, Content: strPtr("ok"), ToolCallID: "call_1"},
	}}
	out := Inject(request, "# Rules")
	if len(out.Messages) != 4 {
		t.Fatalf("messages = %d, want 4", len(out.Messages))
	}
	roles := []contracts.Role{out.Messages[0].Role, out.Messages[1].Role, out.Messages[2].Role, out.Messages[3].Role}
	if roles[0] != contracts.RoleSystem || roles[1] != contracts.RoleUser || roles[2] != contracts.RoleAssistant || roles[3] != contracts.RoleTool {
		t.Fatalf("roles = %v", roles)
	}
	if out.Messages[2].ToolCalls[0].ID != "call_1" || out.Messages[3].ToolCallID != "call_1" || out.Messages[3].Text() != "ok" {
		t.Fatalf("tool turns changed: %+v", out.Messages[2:])
	}
}

func TestInjectEmptyRulesIsNoOpAndIdempotent(t *testing.T) {
	request := contracts.CanonicalRequest{Model: "m", Messages: []contracts.Message{textMessage(contracts.RoleUser, "hello")}}
	untouched := Inject(request, "   ")
	if len(untouched.Messages) != 1 || untouched.Messages[0].Role != contracts.RoleUser {
		t.Fatalf("empty rules changed request: %+v", untouched.Messages)
	}

	const rules = "# Using tools\n - Use a purpose-built tool whenever one fits."
	once := Inject(request, rules)
	twice := Inject(once, rules)
	if twice.Messages[0].Text() != once.Messages[0].Text() {
		t.Fatalf("second inject stacked a duplicate: %q", twice.Messages[0].Text())
	}
	if strings.Count(twice.Messages[0].Text(), rules) != 1 {
		t.Fatalf("rules count = %d, want 1", strings.Count(twice.Messages[0].Text(), rules))
	}
}

func TestOperatorPromptModesInteraction(t *testing.T) {
	const rules = "# Using tools\n - Use a purpose-built tool whenever one fits."
	request := contracts.CanonicalRequest{Model: "m", Messages: []contracts.Message{textMessage(contracts.RoleUser, "hello")}}
	injected := Inject(request, rules)
	rows := make([]any, 0, len(injected.Messages))
	for _, message := range injected.Messages {
		rows = append(rows, map[string]any{"role": string(message.Role), "content": message.Text()})
	}
	kept := map[string]bool{}
	for _, mode := range []string{"passthrough", "append", "replace"} {
		merged, _ := prompt.ApplyPrompt(append([]any{}, rows...), "运营提示", mode)
		for _, row := range merged {
			object, _ := row.(map[string]any)
			if strings.Contains(object["content"].(string), rules) {
				kept[mode] = true
			}
		}
	}
	if !kept["passthrough"] || !kept["append"] || kept["replace"] {
		t.Fatalf("mode interaction = %v", kept)
	}
}

func strPtr(text string) *string { return &text }
