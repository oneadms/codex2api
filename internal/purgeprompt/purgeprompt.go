package purgeprompt

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	MaxTemplateBytes = 64 * 1024
	DefaultMarker    = "[gw-policy]"
)

var (
	ErrTemplateEmpty  = errors.New("purgeprompt: template is empty")
	ErrTemplateTooBig = errors.New("purgeprompt: template exceeds size limit")
	ErrBodyNotObject  = errors.New("purgeprompt: request body is not a JSON object")
	ErrNoInstruction  = errors.New("purgeprompt: invalid instruction field")
)

const (
	chatmlLine   = "<|im_start|>system:"
	projectOpen  = "<project_instructions>"
	projectClose = "</project_instructions>"
)

var (
	chatmlHeader   = regexp.MustCompile(`(?i)<\|im_start\|>[ \t]*system[ \t]*:\n?`)
	chatmlEnvelope = regexp.MustCompile(`(?i)<\|im_start\|>system:|<\|im_(?:start|end)\|>|</?project_instructions>`)
)

func NormalizeText(text string) string {
	return strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
}

func normalizeChatML(text string) string {
	text = chatmlHeader.ReplaceAllString(strings.TrimPrefix(text, "\ufeff"), chatmlLine+"\n")
	lower := strings.ToLower(text)
	if strings.Contains(lower, projectOpen) && !strings.Contains(lower, projectClose) {
		text = strings.TrimRight(text, " \t\n") + "\n" + projectClose
	}
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		lines[index] = strings.TrimRight(line, " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// 网关不执行插值，但导入模板时保留 dsh-purge 对占位符的原有转义规则。
func escapeInterpolation(text string) string {
	if !strings.Contains(text, "{{") {
		return text
	}
	var output strings.Builder
	for index := 0; index < len(text); {
		if strings.HasPrefix(text[index:], "{{") {
			end := strings.Index(text[index+2:], "}}")
			if end < 0 {
				output.WriteString(strings.ReplaceAll(text[index:], "{{", "{ {"))
				break
			}
			name := text[index+2 : index+2+end]
			switch name {
			case "cwd", "model", "provider":
				output.WriteString(text[index : index+2+end+2])
			default:
				output.WriteString("{ {" + name + "}}")
			}
			index += 2 + end + 2
			continue
		}
		output.WriteByte(text[index])
		index++
	}
	return output.String()
}

// Render 返回预览和转发共用的指令文本；大小限制作用于模板和前缀，不包含自动追加的标记。
func Render(template, prefix, marker string) (string, error) {
	body := NormalizeText(template)
	prefix = NormalizeText(prefix)
	if size := len(body) + len(prefix); size > MaxTemplateBytes {
		return "", fmt.Errorf("%w: %d > %d", ErrTemplateTooBig, size, MaxTemplateBytes)
	}
	body = strings.TrimSpace(chatmlEnvelope.ReplaceAllString(escapeInterpolation(normalizeChatML(body)), ""))
	if body == "" {
		return "", ErrTemplateEmpty
	}
	if prefix != "" {
		body = prefix + "\n\n" + body
	}
	marker = strings.TrimSpace(marker)
	if marker == "" {
		marker = DefaultMarker
	}
	if !strings.Contains(body, marker) {
		body += "\n\n" + marker
	}
	return body, nil
}
