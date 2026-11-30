package purgeprompt

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	ProtocolChat      = "chat_completions"
	ProtocolResponses = "responses"
	ProtocolAnthropic = "anthropic_messages"
	ProtocolGemini    = "gemini_generate_content"
)

type Result struct {
	Body    []byte
	Applied bool
	Skipped string
}

// Transform 只嵌入已渲染的系统指令。去重核对指令位置的完整文本，不检查对话历史。
func Transform(protocol string, body []byte, instruction string) (Result, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || !gjson.ValidBytes(body) {
		return Result{}, ErrBodyNotObject
	}
	var out []byte
	var err error
	switch protocol {
	case ProtocolChat:
		out, err = injectChat(body, instruction)
	case ProtocolResponses:
		out, err = appendInstruction(body, "instructions", gjson.GetBytes(body, "instructions"), instruction)
	case ProtocolAnthropic:
		out, err = injectAnthropic(body, instruction)
	case ProtocolGemini:
		out, err = injectGemini(body, instruction)
	default:
		return Result{Skipped: "unsupported_protocol"}, nil
	}
	if err != nil {
		return Result{}, err
	}
	if out == nil {
		return Result{Skipped: "already_present"}, nil
	}
	return Result{Body: out, Applied: true}, nil
}

func injectChat(body []byte, instruction string) ([]byte, error) {
	messages := gjson.GetBytes(body, "messages")
	if !messages.IsArray() {
		return nil, ErrNoInstruction
	}
	existing := messages.Array()
	index := 0
	for index < len(existing) {
		message := existing[index]
		role := strings.ToLower(strings.TrimSpace(message.Get("role").String()))
		if role != "system" && role != "developer" {
			break
		}
		content := message.Get("content")
		if role == "system" && content.Type == gjson.String && content.String() == instruction {
			return nil, nil
		}
		index++
	}
	block, err := json.Marshal(map[string]string{"role": "system", "content": instruction})
	if err != nil {
		return nil, err
	}
	spliced := make([]json.RawMessage, 0, len(existing)+1)
	for position, message := range existing {
		if position == index {
			spliced = append(spliced, json.RawMessage(block))
		}
		spliced = append(spliced, json.RawMessage(message.Raw))
	}
	if index == len(existing) {
		spliced = append(spliced, json.RawMessage(block))
	}
	merged, err := json.Marshal(spliced)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(body, "messages", merged)
}

func appendInstruction(body []byte, path string, field gjson.Result, instruction string) ([]byte, error) {
	if field.Type != gjson.Null && field.Type != gjson.String {
		return nil, ErrNoInstruction
	}
	existing := field.String()
	if existing == instruction || strings.HasSuffix(existing, "\n\n"+instruction) {
		return nil, nil
	}
	if existing != "" {
		instruction = existing + "\n\n" + instruction
	}
	return sjson.SetBytes(body, path, instruction)
}

func injectAnthropic(body []byte, instruction string) ([]byte, error) {
	system := gjson.GetBytes(body, "system")
	if !system.IsArray() {
		return appendInstruction(body, "system", system, instruction)
	}
	for _, block := range system.Array() {
		text := block.Get("text")
		if block.Get("type").String() == "text" && text.Type == gjson.String && text.String() == instruction {
			return nil, nil
		}
	}
	return sjson.SetBytes(body, "system.-1", map[string]string{"type": "text", "text": instruction})
}

func injectGemini(body []byte, instruction string) ([]byte, error) {
	key := "systemInstruction"
	system := gjson.GetBytes(body, key)
	// 原生转发在两个别名同时存在时使用 snake_case。
	if alternate := gjson.GetBytes(body, "system_instruction"); alternate.Exists() {
		key = "system_instruction"
		system = alternate
	}
	parts := system.Get("parts")
	if (system.Type != gjson.Null && !system.IsObject()) || (parts.Type != gjson.Null && !parts.IsArray()) {
		return nil, ErrNoInstruction
	}
	for _, part := range parts.Array() {
		text := part.Get("text")
		if text.Type == gjson.String && text.String() == instruction {
			return nil, nil
		}
	}
	block := map[string]string{"text": instruction}
	if parts.Type == gjson.Null {
		return sjson.SetBytes(body, key+".parts", []map[string]string{block})
	}
	return sjson.SetBytes(body, key+".parts.-1", block)
}
