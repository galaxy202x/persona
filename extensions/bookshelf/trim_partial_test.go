package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// TestLibraryMetaExtractsUTF8AuthorAcrossCutAlignments verifies that listing
// UTF-8 TXT books longer than the 4 KiB metadata probe (and short UTF-8 files
// without a trailing newline) preserves valid UTF-8 so author detection does
// not fall back to GB18030 mojibake.
func TestLibraryMetaExtractsUTF8AuthorAcrossCutAlignments(t *testing.T) {
	books := t.TempDir()

	// Exercise all 3 byte alignments modulo a 3-byte CJK rune at byte 4096.
	for pad := 0; pad < 3; pad++ {
		header := fmt.Sprintf("测试小说\n作者：张三\n%s", strings.Repeat("a", pad))
		body := strings.Repeat("风雨如晦鸡鸣不已", 300) // > 7 KiB UTF-8
		name := fmt.Sprintf("novel-pad-%d.txt", pad)
		if err := os.WriteFile(filepath.Join(books, name), []byte(header+body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Short UTF-8 file ending on a multi-byte rune without a trailing newline.
	if err := os.WriteFile(filepath.Join(books, "short.txt"), []byte("作者：李四"), 0o644); err != nil {
		t.Fatal(err)
	}

	// GBK novel longer than 4 KiB whose 4096th byte splits a 2-byte GBK rune.
	gbkText := "测试小说\n作者：王五\na" + strings.Repeat("风雨如晦", 1200)
	if err := os.WriteFile(filepath.Join(books, "gbk-novel.txt"), gbk(t, gbkText), 0o644); err != nil {
		t.Fatal(err)
	}

	// UTF-16LE and UTF-16BE novels > 4 KiB, including a surrogate pair split across byte 4096.
	for _, be := range []bool{false, true} {
		// Header + padding so byte 4094..4095 holds the high surrogate of U+1F600.
		prefix := "测试小说\n作者：赵六\n"
		prefixRunes := utf16.Encode([]rune(prefix))
		needUnits := (4094 - 2) / 2 // subtract 2-byte BOM
		fill := strings.Repeat("风", needUnits-len(prefixRunes))
		full := prefix + fill + "\U0001F600后续章节"
		raw := encodeUTF16WithBOM(full, be)
		name := "utf16le.txt"
		if be {
			name = "utf16be.txt"
		}
		if err := os.WriteFile(filepath.Join(books, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	lib := &Library{Dir: books}
	list, err := lib.List()
	if err != nil {
		t.Fatal(err)
	}
	authors := make(map[string]string, len(list))
	for _, e := range list {
		authors[filepath.Base(e.Path)] = e.Author
	}

	for pad := 0; pad < 3; pad++ {
		name := fmt.Sprintf("novel-pad-%d.txt", pad)
		if got := authors[name]; got != "张三" {
			t.Errorf("%s: author = %q, want %q", name, got, "张三")
		}
	}
	if got := authors["short.txt"]; got != "李四" {
		t.Errorf("short.txt: author = %q, want %q", got, "李四")
	}
	if got := authors["gbk-novel.txt"]; got != "王五" {
		t.Errorf("gbk-novel.txt: author = %q, want %q", got, "王五")
	}
	if got := authors["utf16le.txt"]; got != "赵六" {
		t.Errorf("utf16le.txt: author = %q, want %q", got, "赵六")
	}
	if got := authors["utf16be.txt"]; got != "赵六" {
		t.Errorf("utf16be.txt: author = %q, want %q", got, "赵六")
	}
}

func TestTrimPartialUTF8AndUTF16Property(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		alphabet := []rune{'a', 'Z', '\n', 'é', 'ü', '中', '文', '张', '三', '\U0001F600', '\U0001F4D6'}
		count := rapid.IntRange(1, 64).Draw(rt, "count")
		var sb strings.Builder
		for i := 0; i < count; i++ {
			sb.WriteRune(alphabet[rapid.IntRange(0, len(alphabet)-1).Draw(rt, "rune")])
		}
		s := sb.String()
		withBOM := rapid.Bool().Draw(rt, "utf8BOM")
		raw := []byte(s)
		if withBOM {
			raw = append([]byte{0xEF, 0xBB, 0xBF}, raw...)
		}
		cut := rapid.IntRange(0, len(raw)).Draw(rt, "cut")
		prefix := append([]byte(nil), raw[:cut]...)

		trimmed := trimPartial(prefix)
		if !utf8.Valid(trimmed) {
			rt.Fatalf("trimPartial produced invalid UTF-8 for cut=%d len=%d", cut, len(raw))
		}
		// Must equal the exact longest complete-rune prefix of raw[:cut].
		wantLen := 0
		for wantLen < len(prefix) {
			_, size := utf8.DecodeRune(prefix[wantLen:])
			if !utf8.FullRune(prefix[wantLen:]) {
				break
			}
			wantLen += size
		}
		if len(trimmed) != wantLen {
			rt.Fatalf("trimPartial len = %d, want exact rune boundary %d (cut=%d)", len(trimmed), wantLen, cut)
		}
		if _, enc, err := DecodeText(trimmed); err != nil || enc != "UTF-8" {
			rt.Fatalf("DecodeText(trimmed) = (%s, %v), want UTF-8", enc, err)
		}

		// UTF-16 LE/BE with BOM cut at any offset >= 2 must remain decodable without error.
		be := rapid.Bool().Draw(rt, "utf16BE")
		u16 := encodeUTF16WithBOM(s, be)
		u16Cut := rapid.IntRange(2, len(u16)).Draw(rt, "u16Cut")
		u16Trimmed := trimPartial(append([]byte(nil), u16[:u16Cut]...))
		if len(u16Trimmed)%2 != 0 {
			rt.Fatalf("UTF-16 trimPartial produced odd length %d", len(u16Trimmed))
		}
		decoded, enc, err := DecodeText(u16Trimmed)
		if err != nil || enc != "UTF-16" {
			rt.Fatalf("DecodeText(utf16 trimmed) = (%s, %v), want UTF-16", enc, err)
		}
		if !strings.HasPrefix(s, decoded) {
			rt.Fatalf("decoded UTF-16 prefix %q is not a prefix of %q", decoded, s)
		}
	})
}

func encodeUTF16WithBOM(s string, be bool) []byte {
	units := utf16.Encode([]rune(s))
	out := make([]byte, 2+len(units)*2)
	if be {
		out[0], out[1] = 0xFE, 0xFF
		for i, u := range units {
			out[2+i*2] = byte(u >> 8)
			out[2+i*2+1] = byte(u)
		}
	} else {
		out[0], out[1] = 0xFF, 0xFE
		for i, u := range units {
			out[2+i*2] = byte(u)
			out[2+i*2+1] = byte(u >> 8)
		}
	}
	return out
}
