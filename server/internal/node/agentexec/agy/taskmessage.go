package agy

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// taskMessageRead: a message file is read up to this many bytes (its sender and first words are at the start).
const taskMessageRead = 4 << 10

// ReadTaskMessage reads one message file of conversation: the task whose end it reports (from <conversation>/task-N,
// "Task id … finished" or "Task id … was canceled"), or the time of a restart notice (from system,
// "… stopped due to server restart"). ok is false for a file that could not be read or is not complete yet.
func ReadTaskMessage(path, conversation string) (task string, restart time.Time, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", time.Time{}, false
	}
	defer f.Close()
	head := make([]byte, taskMessageRead)
	k, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", time.Time{}, false
	}
	head = head[:k]
	if k == 0 {
		return "", time.Time{}, false
	}
	if k < taskMessageRead && !bytes.HasSuffix(bytes.TrimSpace(head), []byte{'}'}) {
		return "", time.Time{}, false
	}
	fields := parseTaskMessageFields(head)
	switch {
	case strings.HasPrefix(fields.sender, conversation+"/") && taskEndedContent(fields.content):
		if name := strings.TrimPrefix(fields.sender, conversation+"/"); agyTaskName.MatchString(name) {
			task = name
		}
	case fields.sender == "system" && strings.Contains(fields.content, "stopped due to server restart"):
		if t, err := time.Parse(time.RFC3339Nano, fields.timestamp); err == nil {
			restart = t
		}
	}
	return task, restart, true
}

// taskEndedContent reports whether a task message's content announces that the task has ended: finished, failed,
// canceled, killed or stopped, the ends the transcript's task list knows too (agyTaskEnd). Only the first line is
// checked so command output after a newline cannot match.
func taskEndedContent(content string) bool {
	if !strings.HasPrefix(content, "Task id ") {
		return false
	}
	line, _, _ := strings.Cut(content, "\n")
	return agyTaskEndIn(line) != nil
}

type taskMessageFields struct {
	sender    string
	content   string
	timestamp string
}

// parseTaskMessageFields scans top-level JSON object string fields ("sender",
// "content", "timestamp") from a complete or prefix-truncated JSON message,
// handling arbitrary JSON whitespace, skipping nested objects/arrays, and
// decoding standard JSON string escapes including \uXXXX surrogate pairs.
func parseTaskMessageFields(head []byte) taskMessageFields {
	var out taskMessageFields
	i := skipJSONWS(head, 0)
	if i >= len(head) || head[i] != '{' {
		return out
	}
	i = skipJSONWS(head, i+1)
	for i < len(head) && head[i] != '}' {
		if head[i] != '"' {
			return out
		}
		key, next, closed := readJSONStringPrefix(head, i)
		if !closed {
			return out
		}
		i = skipJSONWS(head, next)
		if i >= len(head) || head[i] != ':' {
			return out
		}
		i = skipJSONWS(head, i+1)
		if i >= len(head) {
			return out
		}
		switch key {
		case "sender", "content", "timestamp":
			if head[i] == '"' {
				val, end, closedVal := readJSONStringPrefix(head, i)
				switch key {
				case "sender":
					out.sender = val
				case "content":
					out.content = val
				case "timestamp":
					out.timestamp = val
				}
				if !closedVal {
					return out
				}
				i = end
			} else {
				switch key {
				case "sender":
					out.sender = ""
				case "content":
					out.content = ""
				case "timestamp":
					out.timestamp = ""
				}
				end, ok := skipJSONValue(head, i)
				if !ok {
					return out
				}
				i = end
			}
		default:
			end, ok := skipJSONValue(head, i)
			if !ok {
				return out
			}
			i = end
		}
		i = skipJSONWS(head, i)
		if i < len(head) && head[i] == ',' {
			i = skipJSONWS(head, i+1)
			continue
		}
		break
	}
	return out
}

func skipJSONWS(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func readJSONStringPrefix(b []byte, start int) (string, int, bool) {
	if start >= len(b) || b[start] != '"' {
		return "", start, false
	}
	var sb strings.Builder
	for j := start + 1; j < len(b); {
		c := b[j]
		if c == '"' {
			return sb.String(), j + 1, true
		}
		if c == '\\' {
			if j+1 >= len(b) {
				return sb.String(), len(b), false
			}
			switch b[j+1] {
			case '"', '\\', '/':
				sb.WriteByte(b[j+1])
				j += 2
			case 'b':
				sb.WriteByte('\b')
				j += 2
			case 'f':
				sb.WriteByte('\f')
				j += 2
			case 'n':
				sb.WriteByte('\n')
				j += 2
			case 'r':
				sb.WriteByte('\r')
				j += 2
			case 't':
				sb.WriteByte('\t')
				j += 2
			case 'u':
				if j+6 > len(b) {
					return sb.String(), len(b), false
				}
				r1, ok := parseHex4(b[j+2 : j+6])
				if !ok {
					sb.WriteRune(unicode.ReplacementChar)
					j += 2
					continue
				}
				if utf16.IsSurrogate(r1) {
					if r1 >= 0xD800 && r1 <= 0xDBFF {
						if j+12 <= len(b) {
							if b[j+6] == '\\' && b[j+7] == 'u' {
								if r2, ok2 := parseHex4(b[j+8 : j+12]); ok2 {
									if dec := utf16.DecodeRune(r1, r2); dec != unicode.ReplacementChar {
										sb.WriteRune(dec)
										j += 12
										continue
									}
								}
							}
						} else if isPartialUnicodeEscape(b[j+6:]) {
							return sb.String(), len(b), false
						}
					}
					sb.WriteRune(unicode.ReplacementChar)
					j += 6
					continue
				}
				sb.WriteRune(r1)
				j += 6
			default:
				sb.WriteByte(b[j+1])
				j += 2
			}
			continue
		}
		if c >= utf8.RuneSelf {
			if !utf8.FullRune(b[j:]) {
				return sb.String(), len(b), false
			}
			_, size := utf8.DecodeRune(b[j:])
			sb.Write(b[j : j+size])
			j += size
			continue
		}
		sb.WriteByte(c)
		j++
	}
	return sb.String(), len(b), false
}

func isPartialUnicodeEscape(tail []byte) bool {
	if len(tail) == 0 {
		return true
	}
	if tail[0] != '\\' {
		return false
	}
	if len(tail) == 1 {
		return true
	}
	if tail[1] != 'u' {
		return false
	}
	for _, c := range tail[2:] {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func parseHex4(b []byte) (rune, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var v rune
	for _, c := range b {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			v |= rune(c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			v |= rune(c - 'A' + 10)
		default:
			return 0, false
		}
	}
	return v, true
}

func skipJSONString(b []byte, start int) (int, bool) {
	if start >= len(b) || b[start] != '"' {
		return start, false
	}
	for j := start + 1; j < len(b); j++ {
		if b[j] == '"' {
			return j + 1, true
		}
		if b[j] == '\\' {
			j++
			if j >= len(b) {
				return len(b), false
			}
		}
	}
	return len(b), false
}

func skipJSONValue(b []byte, i int) (int, bool) {
	if i >= len(b) {
		return i, false
	}
	switch b[i] {
	case '"':
		return skipJSONString(b, i)
	case '{', '[':
		depth := 1
		j := i + 1
		for j < len(b) && depth > 0 {
			switch b[j] {
			case '"':
				next, ok := skipJSONString(b, j)
				if !ok {
					return len(b), false
				}
				j = next
			case '{', '[':
				depth++
				j++
			case '}', ']':
				depth--
				j++
			default:
				j++
			}
		}
		if depth != 0 {
			return len(b), false
		}
		return j, true
	default:
		j := i
		for j < len(b) {
			switch b[j] {
			case ' ', '\t', '\r', '\n', ',', '}', ']':
				return j, j > i
			default:
				j++
			}
		}
		return j, j > i
	}
}
