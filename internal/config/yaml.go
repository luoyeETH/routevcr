package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type yamlLine struct {
	num    int
	indent int
	text   string
}

// parseYAMLToJSON converts a clean YAML subset (mappings, sequences, nested
// objects, flow lists/maps, quoted/unquoted scalars, comments) into canonical
// JSON bytes for strict struct unmarshaling with zero third-party dependencies.
func parseYAMLToJSON(src []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(src)
	if len(trimmed) == 0 {
		return []byte("{}"), nil
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		return trimmed, nil
	}

	rawLines := strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n")
	lines := make([]yamlLine, 0, len(rawLines))
	for i, raw := range rawLines {
		cleaned := stripYAMLComment(raw)
		if strings.TrimSpace(cleaned) == "" {
			continue
		}
		trimmedLine := strings.TrimSpace(cleaned)
		if trimmedLine == "---" || trimmedLine == "..." {
			continue
		}
		indent := countLeadingSpaces(cleaned)
		if strings.ContainsRune(cleaned[:indent], '\t') {
			return nil, fmt.Errorf("yaml line %d: tabs are not allowed for indentation", i+1)
		}
		lines = append(lines, yamlLine{
			num:    i + 1,
			indent: indent,
			text:   strings.TrimSpace(cleaned[indent:]),
		})
	}
	if len(lines) == 0 {
		return []byte("{}"), nil
	}

	p := &yamlParser{lines: lines}
	val, err := p.parseBlock(lines[0].indent)
	if err != nil {
		return nil, err
	}
	return json.Marshal(val)
}

type yamlParser struct {
	lines []yamlLine
	pos   int
}

func (p *yamlParser) parseBlock(minIndent int) (any, error) {
	if p.pos >= len(p.lines) {
		return nil, nil
	}
	cur := p.lines[p.pos]
	if isSequenceItem(cur.text) {
		return p.parseSequence(cur.indent)
	}
	return p.parseMapping(cur.indent)
}

func (p *yamlParser) parseSequence(seqIndent int) ([]any, error) {
	out := make([]any, 0)
	for p.pos < len(p.lines) {
		line := p.lines[p.pos]
		if line.indent < seqIndent {
			break
		}
		if line.indent > seqIndent {
			return nil, fmt.Errorf("yaml line %d: unexpected indentation in sequence", line.num)
		}
		if !isSequenceItem(line.text) {
			break
		}

		rest := strings.TrimSpace(strings.TrimPrefix(line.text, "-"))
		p.pos++

		if rest == "" {
			if p.pos < len(p.lines) && p.lines[p.pos].indent > seqIndent {
				val, err := p.parseBlock(p.lines[p.pos].indent)
				if err != nil {
					return nil, err
				}
				out = append(out, val)
			} else {
				out = append(out, nil)
			}
			continue
		}

		// Inline mapping item on the same line as `- `, e.g. `- name: openai`
		if k, v, ok := splitKeyValue(rest); ok {
			itemMap := make(map[string]any)
			key := unquoteScalar(k)
			if v == "" {
				if p.pos < len(p.lines) && p.lines[p.pos].indent > seqIndent+1 {
					nested, err := p.parseBlock(p.lines[p.pos].indent)
					if err != nil {
						return nil, err
					}
					itemMap[key] = nested
				} else {
					itemMap[key] = nil
				}
			} else {
				parsedVal, err := parseInlineValue(v, line.num)
				if err != nil {
					return nil, err
				}
				itemMap[key] = parsedVal
			}

			// Consume sibling mapping keys belonging to this sequence object.
			if p.pos < len(p.lines) && p.lines[p.pos].indent > seqIndent {
				siblingIndent := p.lines[p.pos].indent
				if !isSequenceItem(p.lines[p.pos].text) {
					more, err := p.parseMapping(siblingIndent)
					if err != nil {
						return nil, err
					}
					for mk, mv := range more {
						itemMap[mk] = mv
					}
				}
			}
			out = append(out, itemMap)
			continue
		}

		val, err := parseInlineValue(rest, line.num)
		if err != nil {
			return nil, err
		}
		out = append(out, val)
	}
	return out, nil
}

func (p *yamlParser) parseMapping(mapIndent int) (map[string]any, error) {
	out := make(map[string]any)
	for p.pos < len(p.lines) {
		line := p.lines[p.pos]
		if line.indent < mapIndent {
			break
		}
		if line.indent > mapIndent {
			return nil, fmt.Errorf("yaml line %d: unexpected indentation in mapping", line.num)
		}
		if isSequenceItem(line.text) {
			break
		}

		k, v, ok := splitKeyValue(line.text)
		if !ok {
			return nil, fmt.Errorf("yaml line %d: expected key: value mapping entry, got %q", line.num, line.text)
		}
		key := unquoteScalar(k)
		p.pos++

		if v == "" {
			if p.pos < len(p.lines) && p.lines[p.pos].indent > mapIndent {
				nested, err := p.parseBlock(p.lines[p.pos].indent)
				if err != nil {
					return nil, err
				}
				out[key] = nested
			} else if p.pos < len(p.lines) && p.lines[p.pos].indent == mapIndent && isSequenceItem(p.lines[p.pos].text) {
				// Allow zero-indented sequences under a mapping key (common YAML style).
				nested, err := p.parseSequence(mapIndent)
				if err != nil {
					return nil, err
				}
				out[key] = nested
			} else {
				out[key] = nil
			}
			continue
		}

		val, err := parseInlineValue(v, line.num)
		if err != nil {
			return nil, err
		}
		out[key] = val
	}
	return out, nil
}

func isSequenceItem(text string) bool {
	return text == "-" || strings.HasPrefix(text, "- ")
}

func countLeadingSpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

func stripYAMLComment(line string) string {
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inDouble {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if ch == '"' {
			inDouble = true
		} else if ch == '\'' {
			inSingle = true
		} else if ch == '#' {
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return strings.TrimRight(line[:i], " \t")
			}
		}
	}
	return strings.TrimRight(line, " \t")
}

func splitKeyValue(s string) (key, val string, ok bool) {
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inDouble {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if ch == '"' {
			inDouble = true
		} else if ch == '\'' {
			inSingle = true
		} else if ch == ':' {
			if i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t' {
				return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
			}
		}
	}
	return "", "", false
}

func parseInlineValue(raw string, lineNum int) (any, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if strings.HasPrefix(s, "[") {
		if !strings.HasSuffix(s, "]") {
			return nil, fmt.Errorf("yaml line %d: unterminated flow sequence", lineNum)
		}
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return []any{}, nil
		}
		parts, err := splitFlowItems(inner, lineNum)
		if err != nil {
			return nil, err
		}
		out := make([]any, 0, len(parts))
		for _, part := range parts {
			v, err := parseInlineValue(part, lineNum)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	if strings.HasPrefix(s, "{") {
		if !strings.HasSuffix(s, "}") {
			return nil, fmt.Errorf("yaml line %d: unterminated flow mapping", lineNum)
		}
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return map[string]any{}, nil
		}
		parts, err := splitFlowItems(inner, lineNum)
		if err != nil {
			return nil, err
		}
		out := make(map[string]any, len(parts))
		for _, part := range parts {
			k, v, ok := splitKeyValue(part)
			if !ok {
				return nil, fmt.Errorf("yaml line %d: invalid flow mapping entry %q", lineNum, part)
			}
			val, err := parseInlineValue(v, lineNum)
			if err != nil {
				return nil, err
			}
			out[unquoteScalar(k)] = val
		}
		return out, nil
	}
	return parseScalar(s, lineNum)
}

func splitFlowItems(s string, lineNum int) ([]string, error) {
	var parts []string
	depthBracket := 0
	depthBrace := 0
	inSingle := false
	inDouble := false
	escaped := false
	start := 0

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inDouble {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		switch ch {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '[':
			depthBracket++
		case ']':
			depthBracket--
		case '{':
			depthBrace++
		case '}':
			depthBrace--
		case ',':
			if depthBracket == 0 && depthBrace == 0 {
				parts = append(parts, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if inSingle || inDouble || depthBracket != 0 || depthBrace != 0 {
		return nil, fmt.Errorf("yaml line %d: unbalanced quotes or brackets in flow expression", lineNum)
	}
	tail := strings.TrimSpace(s[start:])
	if tail != "" {
		parts = append(parts, tail)
	}
	return parts, nil
}

func parseScalar(s string, lineNum int) (any, error) {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		u, err := strconv.Unquote(s)
		if err != nil {
			return nil, fmt.Errorf("yaml line %d: invalid double-quoted string: %w", lineNum, err)
		}
		return u, nil
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	}
	switch strings.ToLower(s) {
	case "null", "~":
		return nil, nil
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return i, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && !strings.ContainsAny(s, "nNiI") {
		return f, nil
	}
	return s, nil
}

func unquoteScalar(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	return s
}
