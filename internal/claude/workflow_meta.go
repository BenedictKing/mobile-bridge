package claude

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A workflow script opens with `export const meta = {…}`, which Claude Code
// requires to be a pure literal. While a run is going, that literal is the only
// record of the phases still ahead, so it is read here without running anything.

type workflowPhase struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

var workflowMetaPattern = regexp.MustCompile(`(?m)^\s*export\s+const\s+meta\s*=\s*`)

// scriptPhases returns the phases a workflow script declares, nil when its
// meta cannot be read.
func scriptPhases(script string) []workflowPhase {
	at := workflowMetaPattern.FindStringIndex(script)
	if at == nil {
		return nil
	}
	value, err := (&literalReader{text: script, pos: at[1]}).value(0)
	if err != nil {
		return nil
	}
	meta, _ := value.(map[string]any)
	list, _ := meta["phases"].([]any)
	phases := []workflowPhase{}
	for _, item := range list {
		entry, _ := item.(map[string]any)
		title, _ := entry["title"].(string)
		detail, _ := entry["detail"].(string)
		if title != "" {
			phases = append(phases, workflowPhase{Title: title, Detail: detail})
		}
	}
	return phases
}

var errLiteral = errors.New("not a plain literal")

// literalReader reads JavaScript object, array and string literals. Any other
// value (numbers, booleans, null) comes back as nil: no caller needs them.
type literalReader struct {
	text string
	pos  int
}

const literalMaxDepth = 16

func (r *literalReader) space() {
	for r.pos < len(r.text) {
		rest := r.text[r.pos:]
		switch {
		case strings.HasPrefix(rest, "//"):
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				end = len(rest)
			}
			r.pos += end
		case strings.HasPrefix(rest, "/*"):
			end := strings.Index(rest, "*/")
			if end < 0 {
				r.pos = len(r.text)
				return
			}
			r.pos += end + 2
		case strings.IndexByte(" \t\r\n", rest[0]) >= 0:
			r.pos++
		default:
			return
		}
	}
}

func (r *literalReader) peek() byte {
	r.space()
	if r.pos < len(r.text) {
		return r.text[r.pos]
	}
	return 0
}

func (r *literalReader) value(depth int) (any, error) {
	if depth > literalMaxDepth {
		return nil, errLiteral
	}
	switch r.peek() {
	case '{':
		return r.object(depth)
	case '[':
		return r.array(depth)
	case '\'', '"', '`':
		return r.quoted()
	case 0:
		return nil, errLiteral
	}
	if r.word() == "" {
		return nil, errLiteral
	}
	return nil, nil
}

// word consumes an identifier or a number.
func (r *literalReader) word() string {
	start := r.pos
	for r.pos < len(r.text) {
		char, size := utf8.DecodeRuneInString(r.text[r.pos:])
		if strings.ContainsRune(" \t\r\n,:{}[]()'\"`/;+*=", char) {
			break
		}
		r.pos += size
	}
	return r.text[start:r.pos]
}

func (r *literalReader) object(depth int) (any, error) {
	r.pos++
	result := map[string]any{}
	for {
		var key string
		switch r.peek() {
		case '}':
			r.pos++
			return result, nil
		case '\'', '"':
			text, err := r.quoted()
			if err != nil {
				return nil, err
			}
			key = text
		default:
			if key = r.word(); key == "" {
				return nil, errLiteral
			}
		}
		if r.peek() != ':' {
			return nil, errLiteral
		}
		r.pos++
		value, err := r.value(depth + 1)
		if err != nil {
			return nil, err
		}
		result[key] = value
		if err := r.separator('}'); err != nil {
			return nil, err
		}
	}
}

func (r *literalReader) array(depth int) (any, error) {
	r.pos++
	result := []any{}
	for {
		if r.peek() == ']' {
			r.pos++
			return result, nil
		}
		value, err := r.value(depth + 1)
		if err != nil {
			return nil, err
		}
		result = append(result, value)
		if err := r.separator(']'); err != nil {
			return nil, err
		}
	}
}

// separator consumes a comma; the closing bracket is left for the caller.
func (r *literalReader) separator(end byte) error {
	switch r.peek() {
	case ',':
		r.pos++
	case end:
	default:
		return errLiteral
	}
	return nil
}

var simpleEscapes = map[byte]string{'n': "\n", 't': "\t", 'r': "\r", 'b': "\b", 'f': "\f", 'v': "\v", '0': "\x00", '\n': ""}

func (r *literalReader) quoted() (string, error) {
	quote := r.text[r.pos]
	r.pos++
	var out strings.Builder
	for r.pos < len(r.text) {
		char := r.text[r.pos]
		r.pos++
		switch {
		case char == quote:
			return out.String(), nil
		case char == '\n' && quote != '`', char == '$' && quote == '`' && strings.HasPrefix(r.text[r.pos:], "{"):
			return "", errLiteral
		case char != '\\':
			out.WriteByte(char)
		case r.pos >= len(r.text):
			return "", errLiteral
		default:
			escape := r.text[r.pos]
			r.pos++
			if text, ok := simpleEscapes[escape]; ok {
				out.WriteString(text)
			} else if escape == 'u' || escape == 'x' {
				code, err := r.codePoint(escape)
				if err != nil {
					return "", err
				}
				out.WriteRune(code)
			} else {
				out.WriteByte(escape)
			}
		}
	}
	return "", errLiteral
}

func (r *literalReader) codePoint(kind byte) (rune, error) {
	digits, rest := "", r.text[r.pos:]
	if kind == 'u' && strings.HasPrefix(rest, "{") {
		end := strings.IndexByte(rest, '}')
		if end < 0 {
			return 0, errLiteral
		}
		digits = rest[1:end]
		r.pos += end + 1
	} else {
		width := 2
		if kind == 'u' {
			width = 4
		}
		if len(rest) < width {
			return 0, errLiteral
		}
		digits = rest[:width]
		r.pos += width
	}
	code, err := strconv.ParseUint(digits, 16, 21)
	if err != nil {
		return 0, errLiteral
	}
	return rune(code), nil
}
