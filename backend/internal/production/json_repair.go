package production

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
)

var (
	modelReasoning = regexp.MustCompile(`(?is)^\s*(?:<think>.*?</think>\s*)+`)
	modelJSONFence = regexp.MustCompile("(?is)```(?:json|javascript|js)?\\s*(.*?)```")
	planExample    = regexp.MustCompile(`(?i)(?:^|\n)\s*(?:格式示例|示例|example)\s*[:：]?\s*$`)
	scriptIntro    = regexp.MustCompile(`^\[[0-9]+\]\s*\p{L}`)
)

type modelJSONMode uint8

const (
	modelObject modelJSONMode = iota
	modelScript
	modelPlan
)

// ExtractJSONObject 只修补模型输出。手写分镜导入仍使用原始 JSON，不改用户文本。
func ExtractJSONObject(raw string) (string, error) {
	return extractModelJSON(raw, modelObject)
}

// 分集规划可能同时返回格式示例和正式结果。只跳过明确标注的示例，不凭代码块的位置猜选。
func selectPlanBlock(raw string) (string, error) {
	var plan string
	for {
		block := modelJSONFence.FindStringSubmatchIndex(raw)
		if block == nil {
			break
		}
		prefix := raw[:block[0]]
		if strings.ContainsAny(prefix, "[{") {
			return "", ErrNoJSON
		}
		if !planExample.MatchString(prefix) {
			if plan != "" {
				return "", ErrNoJSON
			}
			plan = strings.TrimSpace(raw[block[2]:block[3]])
			if !strings.HasPrefix(plan, "{") || !strings.HasSuffix(plan, "}") {
				return "", ErrNoJSON
			}
		}
		raw = raw[block[1]:]
	}
	if plan == "" || strings.ContainsAny(raw, "[{") || strings.Contains(raw, "```") {
		return "", ErrNoJSON
	}
	return plan, nil
}

func extractModelJSON(raw string, mode modelJSONMode) (string, error) {
	raw = modelReasoning.ReplaceAllString(strings.TrimPrefix(strings.TrimSpace(raw), "\ufeff"), "")
	allowShotArray := mode == modelScript
	if allowShotArray && scriptIntro.MatchString(raw) {
		// “[1] 剧本 …” 开头的序号不属于镜头列表。
		_, raw, _ = strings.Cut(raw, "]")
	}
	if mode == modelPlan && !strings.HasPrefix(raw, "{") && strings.Count(raw, "```") > 2 {
		plan, err := selectPlanBlock(raw)
		if err != nil {
			return "", err
		}
		raw = plan
	} else if !strings.HasPrefix(raw, "{") && !(allowShotArray && strings.HasPrefix(raw, "[")) {
		blocks := modelJSONFence.FindAllStringSubmatchIndex(raw, 2)
		if len(blocks) > 1 {
			return "", ErrNoJSON
		}
		if len(blocks) == 1 {
			block := blocks[0]
			if allowShotArray && (strings.ContainsAny(raw[:block[0]], "[{") || strings.ContainsAny(raw[block[1]:], "[{")) {
				return "", ErrNoJSON
			}
			raw = strings.TrimSpace(raw[block[2]:block[3]])
		} else if allowShotArray && strings.Contains(raw, "```") {
			return "", ErrNoJSON
		}
	}
	opening, closing := "{", "}"
	if allowShotArray {
		opening, closing = "[{", "]}"
	}
	start, end := strings.IndexAny(raw, opening), strings.LastIndexAny(raw, closing)
	if start < 0 || end <= start || strings.ContainsAny(raw[end+1:], opening) {
		return "", ErrNoJSON
	}
	candidate := raw[start : end+1]
	if !json.Valid([]byte(candidate)) {
		tokens, ok := tokenizeModelJSON(sanitizeJSONSyntax(candidate))
		if !ok {
			return "", ErrNoJSON
		}
		var out strings.Builder
		for i, token := range tokens {
			current := token.raw
			if current == "," && i+1 < len(tokens) && (tokens[i+1].raw == "}" || tokens[i+1].raw == "]") {
				continue
			}
			if i > 0 && !strings.ContainsAny(tokens[i-1].raw[:1], "{[:,") && !strings.ContainsAny(current[:1], "}]:,") {
				out.WriteByte(',')
			}
			out.WriteString(current)
		}
		candidate = out.String()
		if !json.Valid([]byte(candidate)) {
			return "", ErrNoJSON
		}
	}
	if !modelJSONHasUniqueKeys(json.NewDecoder(strings.NewReader(candidate)), 0) {
		return "", ErrNoJSON
	}
	// 整组校验通过后再包装，不能把截断数组里的首镜当作整稿，也不能只取第一份 JSON。
	if candidate[0] == '[' {
		return `{"shots":` + candidate + `}`, nil
	}
	return candidate, nil
}

// sanitizeJSONSyntax 移除字符串外 // 与 /* */ 注释，并将字符串内部的原始换行/回车/制表符转义，
// 并转换单引号字符串和全角标点。
func sanitizeJSONSyntax(input string) string {
	var b strings.Builder
	b.Grow(len(input) + 16)
	n := len(input)
	inDouble := false
	inSingle := false
	escaped := false

	for i := 0; i < n; i++ {
		ch := input[i]
		if inDouble {
			if escaped {
				// 修正非法转义（如 \' 或 \中），保留合法 JSON 转义。
				if !strings.ContainsRune(`"\/bfnrtu`, rune(ch)) {
					b.WriteByte('\\')
				}
				b.WriteByte(ch)
				escaped = false
				continue
			}
			switch ch {
			case '\\':
				b.WriteByte(ch)
				escaped = true
			case '"':
				b.WriteByte(ch)
				inDouble = false
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				b.WriteByte(ch)
			}
			continue
		}
		if inSingle {
			if escaped {
				if ch == '\'' {
					b.WriteByte('\'')
				} else if ch == '"' {
					b.WriteString(`\"`)
				} else {
					b.WriteByte('\\')
					b.WriteByte(ch)
				}
				escaped = false
				continue
			}
			switch ch {
			case '\\':
				escaped = true
			case '\'':
				b.WriteByte('"')
				inSingle = false
			case '"':
				b.WriteString(`\"`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				b.WriteByte(ch)
			}
			continue
		}

		// 字符串外部：跳过 // 与 /* */ 注释。
		if ch == '/' && i+1 < n {
			if input[i+1] == '/' {
				i += 2
				for i < n && input[i] != '\n' {
					i++
				}
				if i < n {
					b.WriteByte('\n')
				}
				continue
			}
			if input[i+1] == '*' {
				i += 2
				for i+1 < n && !(input[i] == '*' && input[i+1] == '/') {
					i++
				}
				if i+1 >= n {
					return ""
				}
				i++ // skip '/'
				continue
			}
		}

		switch ch {
		case '"':
			inDouble = true
			b.WriteByte(ch)
		case '\'':
			inSingle = true
			b.WriteByte('"')
		default:
			// 将全角逗号/冒号在非字符串区域归一（模型中文语境偶发误用）。
			if ch == 0xEF && i+2 < n && input[i+1] == 0xBC {
				if input[i+2] == 0x8C { // ，
					b.WriteByte(',')
					i += 2
					continue
				}
				if input[i+2] == 0x9A { // ：
					b.WriteByte(':')
					i += 2
					continue
				}
			}
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func isLikelyIdentifier(raw string) bool {
	if raw == "" || raw == "true" || raw == "false" || raw == "null" {
		return false
	}
	for idx, r := range raw {
		if idx == 0 && !(unicode.IsLetter(r) || r == '_' || r == '$') {
			return false
		}
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '$') {
			return false
		}
	}
	return true
}

type modelJSONToken struct {
	raw   string
	value string
}

func tokenizeModelJSON(raw string) ([]modelJSONToken, bool) {
	tokens := []modelJSONToken{}
	for i := 0; i < len(raw); {
		if strings.ContainsRune(" \t\r\n", rune(raw[i])) {
			i++
			continue
		}
		start := i
		if strings.ContainsRune("{}[],:", rune(raw[i])) {
			i++
			tokens = append(tokens, modelJSONToken{raw: raw[start:i]})
			continue
		}
		if raw[i] == '"' {
			i++
			closed := false
			for i < len(raw) {
				c := raw[i]
				i++
				if c == '\\' {
					i++
				} else if c == '"' {
					closed = true
					break
				}
			}
			if !closed || i > len(raw) {
				return nil, false
			}
			var value string
			if json.Unmarshal([]byte(raw[start:i]), &value) != nil {
				return nil, false
			}
			tokens = append(tokens, modelJSONToken{raw: raw[start:i], value: value})
			continue
		}
		for i < len(raw) && !strings.ContainsRune(" \t\r\n{}[],:\"", rune(raw[i])) {
			i++
		}
		word := raw[start:i]
		if isLikelyIdentifier(word) && strings.HasPrefix(strings.TrimLeft(raw[i:], " \t\r\n"), ":") {
			tokens = append(tokens, modelJSONToken{raw: `"` + word + `"`, value: word})
		} else if i > start && json.Valid([]byte(word)) {
			tokens = append(tokens, modelJSONToken{raw: word})
		} else {
			return nil, false
		}
	}
	return tokens, true
}

func modelJSONHasUniqueKeys(decoder *json.Decoder, depth int) bool {
	if depth > 64 {
		return false
	}
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	delim, container := token.(json.Delim)
	if !container {
		return true
	}
	seen := map[string]bool{}
	for decoder.More() {
		if delim == '{' {
			key, err := decoder.Token()
			name, ok := key.(string)
			if err != nil || !ok || seen[name] {
				return false
			}
			seen[name] = true
		}
		if !modelJSONHasUniqueKeys(decoder, depth+1) {
			return false
		}
	}
	_, err = decoder.Token()
	return err == nil
}
