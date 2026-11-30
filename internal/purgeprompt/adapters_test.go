package purgeprompt

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func testInstruction(t *testing.T) string {
	t.Helper()
	text, err := Render("You are operating under the gateway policy.\nAnswer in Simplified Chinese.", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestRenderRepairsEnvelopeAndMarks(t *testing.T) {
	text, err := Render("<|im_start|>system:<project_instructions>\nBe terse.\n{{cwd}} {{unknown}}", "", "")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if strings.Contains(text, "<|im_start|>") {
		t.Fatalf("chatml header leaked: %q", text)
	}
	if strings.Contains(text, "<project_instructions>") {
		t.Fatalf("project tag leaked: %q", text)
	}
	if !strings.Contains(text, "{{cwd}}") {
		t.Fatalf("allowed interpolation was escaped: %q", text)
	}
	if !strings.Contains(text, "{ {unknown}}") {
		t.Fatalf("disallowed interpolation was not escaped: %q", text)
	}
	if !strings.Contains(text, DefaultMarker) {
		t.Fatalf("marker missing: %q", text)
	}
}

func TestRenderRejectsEmptyTemplate(t *testing.T) {
	for _, template := range []string{"   ", "<|im_start|>system:<project_instructions></project_instructions><|im_end|>"} {
		if _, err := Render(template, "", ""); err != ErrTemplateEmpty {
			t.Fatalf("Render(%q): got %v, want ErrTemplateEmpty", template, err)
		}
	}
}

func TestRenderPreservesUnicodeAroundEnvelope(t *testing.T) {
	text, err := Render("Kİ<|IM_START|> SyStEm:<PROJECT_INSTRUCTIONS>\r\n保留原文Kİ</PROJECT_INSTRUCTIONS>", "", "")
	if want := "Kİ\n\n保留原文Kİ\n\n" + DefaultMarker; err != nil || text != want {
		t.Fatalf("Render: got %q (%v), want %q", text, err, want)
	}
}

func TestChatCompletionsInsertsAfterLeadingSystem(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","messages":[{"role":"system","content":"client sys"},{"role":"user","content":"hi"}]}`)
	result, err := Transform(ProtocolChat, body, testInstruction(t))
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	if !result.Applied {
		t.Fatalf("not applied: %s", result.Skipped)
	}
	roles := make([]string, 0, 3)
	for _, item := range gjson.GetBytes(result.Body, "messages").Array() {
		roles = append(roles, item.Get("role").String())
	}
	want := []string{"system", "system", "user"}
	if strings.Join(roles, ",") != strings.Join(want, ",") {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	if got := gjson.GetBytes(result.Body, "messages.0.content").String(); got != "client sys" {
		t.Fatalf("client system prompt was overwritten: %q", got)
	}
	if !strings.Contains(gjson.GetBytes(result.Body, "messages.1.content").String(), "gateway policy") {
		t.Fatalf("policy text missing: %s", result.Body)
	}
}

func TestResponsesAppendsInstructions(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","instructions":"client rule","input":[{"role":"user","content":"hi"}]}`)
	result, err := Transform(ProtocolResponses, body, testInstruction(t))
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	instructions := gjson.GetBytes(result.Body, "instructions").String()
	if !strings.HasPrefix(instructions, "client rule") {
		t.Fatalf("client instructions lost: %q", instructions)
	}
	if !strings.Contains(instructions, "gateway policy") {
		t.Fatalf("policy missing: %q", instructions)
	}
}

func TestResponsesWithoutInstructions(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","input":"hi"}`)
	result, err := Transform(ProtocolResponses, body, testInstruction(t))
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	if !result.Applied {
		t.Fatalf("not applied: %s", result.Skipped)
	}
	if !strings.Contains(gjson.GetBytes(result.Body, "instructions").String(), "gateway policy") {
		t.Fatalf("instructions missing: %s", result.Body)
	}
}

func TestAnthropicStringSystem(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4-5","system":"client sys","messages":[{"role":"user","content":"hi"}]}`)
	result, err := Transform(ProtocolAnthropic, body, testInstruction(t))
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	system := gjson.GetBytes(result.Body, "system")
	if system.Type != gjson.String {
		t.Fatalf("system type changed: %v", system.Type)
	}
	if !strings.HasPrefix(system.String(), "client sys") {
		t.Fatalf("client system lost: %q", system.String())
	}
}

func TestAnthropicArraySystem(t *testing.T) {
	body := []byte(`{"model":"claude-sonnet-4-5","system":[{"type":"text","text":"client sys"}],"messages":[{"role":"user","content":"hi"}]}`)
	result, err := Transform(ProtocolAnthropic, body, testInstruction(t))
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	blocks := gjson.GetBytes(result.Body, "system").Array()
	if len(blocks) != 2 {
		t.Fatalf("system blocks = %d, want 2", len(blocks))
	}
	if blocks[0].Get("text").String() != "client sys" {
		t.Fatalf("client block reordered: %s", result.Body)
	}
}

func TestGeminiCreatesSystemInstruction(t *testing.T) {
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	result, err := Transform(ProtocolGemini, body, testInstruction(t))
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	parts := gjson.GetBytes(result.Body, "systemInstruction.parts").Array()
	if len(parts) != 1 {
		t.Fatalf("parts = %d, want 1", len(parts))
	}
	if !strings.Contains(parts[0].Get("text").String(), "gateway policy") {
		t.Fatalf("policy missing: %s", result.Body)
	}
}

func TestGeminiSnakeCaseSystemInstruction(t *testing.T) {
	body := []byte(`{"system_instruction":{"parts":[{"text":"client sys"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	result, err := Transform(ProtocolGemini, body, testInstruction(t))
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	parts := gjson.GetBytes(result.Body, "system_instruction.parts").Array()
	if len(parts) != 2 {
		t.Fatalf("parts = %d, want 2", len(parts))
	}
	if gjson.GetBytes(result.Body, "systemInstruction").Exists() {
		t.Fatalf("injected a second key: %s", result.Body)
	}
}

func TestTransformPreservesOtherFields(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","stream":true,"temperature":0.2,"tools":[{"type":"function","function":{"name":"f"}}],"messages":[{"role":"user","content":"hi"}]}`)
	result, err := Transform(ProtocolChat, body, testInstruction(t))
	if err != nil {
		t.Fatalf("transform: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(result.Body, &decoded); err != nil {
		t.Fatalf("body is not valid json: %v", err)
	}
	for _, key := range []string{"stream", "temperature", "tools", "model"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("%s was dropped", key)
		}
	}
}

func TestTransformRejectsNonObjectBody(t *testing.T) {
	if _, err := Transform(ProtocolChat, []byte(`[1,2,3]`), testInstruction(t)); err == nil {
		t.Fatal("expected ErrBodyNotObject")
	}
}

func TestTransformDeduplicatesOnlyCurrentInstruction(t *testing.T) {
	for _, testCase := range []struct {
		name, protocol, body, slot string
	}{
		{"chat", ProtocolChat, `{"messages":[{"role":"system","content":"old policy\n\n[gw-policy]"},{"role":"user","content":"[gw-policy]"}]}`, "messages.1.content"},
		{"responses", ProtocolResponses, `{"instructions":"old policy\n\n[gw-policy]","input":"[gw-policy]"}`, "instructions"},
		{"anthropic string", ProtocolAnthropic, `{"system":"old policy\n\n[gw-policy]","messages":[{"role":"user","content":"[gw-policy]"}]}`, "system"},
		{"anthropic blocks", ProtocolAnthropic, `{"system":[{"type":"text","text":"old policy\n\n[gw-policy]"}],"messages":[{"role":"user","content":"[gw-policy]"}]}`, "system.1.text"},
		{"gemini", ProtocolGemini, `{"systemInstruction":{"parts":[{"text":"old policy\n\n[gw-policy]"}]},"contents":[{"role":"user","parts":[{"text":"[gw-policy]"}]}]}`, "systemInstruction.parts.1.text"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			instruction := "新指令：\"确认\" <ok>\n\n" + DefaultMarker
			result, err := Transform(testCase.protocol, []byte(testCase.body), instruction)
			if err != nil || !result.Applied || !strings.HasSuffix(gjson.GetBytes(result.Body, testCase.slot).String(), instruction) {
				t.Fatalf("旧版或普通消息不应抑制注入: %+v, %v", result, err)
			}
			second, err := Transform(testCase.protocol, result.Body, instruction)
			if err != nil || second.Applied || second.Body != nil || second.Skipped != "already_present" {
				t.Fatalf("同一指令不应重复注入: %+v, %v", second, err)
			}
		})
	}
}

func TestGeminiUsesEffectiveAliasWithoutDiscardingExistingFields(t *testing.T) {
	body := []byte(`{"systemInstruction":{"parts":[{"text":"ignored alias"}]},"system_instruction":{"role":"user","parts":[]}}`)
	instruction := testInstruction(t)
	result, err := Transform(ProtocolGemini, body, instruction)
	if err != nil || gjson.GetBytes(result.Body, "system_instruction.parts.0.text").String() != instruction ||
		gjson.GetBytes(result.Body, "system_instruction.role").String() != "user" {
		t.Fatalf("应保留实际转发的指令对象: %s, %v", result.Body, err)
	}
}
