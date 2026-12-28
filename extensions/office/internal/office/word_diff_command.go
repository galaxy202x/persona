package office

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
)

const wordDiffUsage = "usage: office word-diff old.docx new.docx [--section all|body|tables|added|removed|moved|replaced|unresolved] [--excerpts] [--limit 1..100] [--offset N --revision ID]"

var errWordChanged = errors.New("the Word files or comparison options changed, start again from the first page")

type wordDiffOptions struct {
	paths             []string
	section, revision string
	limit, offset     int
	excerpts          bool
}

func parseWordDiff(args []string) (wordDiffOptions, bool) {
	opt := wordDiffOptions{section: "all", limit: 20}
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			if len(opt.paths) >= 2 || !strings.EqualFold(filepath.Ext(arg), ".docx") || strings.EqualFold(filepath.Base(arg), ".docx") {
				return opt, false
			}
			opt.paths = append(opt.paths, arg)
			continue
		}
		if seen[arg] {
			return opt, false
		}
		seen[arg] = true
		if arg == "--excerpts" {
			opt.excerpts = true
			continue
		}
		i++
		if i >= len(args) {
			return opt, false
		}
		value := args[i]
		switch arg {
		case "--section":
			switch value {
			case "all", "body", "tables", "added", "removed", "replaced", "moved", "unresolved":
				opt.section = value
			default:
				return opt, false
			}
		case "--revision":
			if len(value) != sha256.Size*2 {
				return opt, false
			}
			if _, err := hex.DecodeString(value); err != nil {
				return opt, false
			}
			opt.revision = value
		case "--limit", "--offset":
			n, err := strconv.ParseUint(value, 10, 32)
			if err != nil || n > 2*maxWordParagraphs {
				return opt, false
			}
			if arg == "--limit" {
				if n == 0 || n > 100 {
					return opt, false
				}
				opt.limit = int(n)
			} else {
				opt.offset = int(n)
			}
		default:
			return opt, false
		}
	}
	return opt, len(opt.paths) == 2 && (opt.offset == 0 || opt.revision != "")
}

func compareWordFiles(opt wordDiffOptions) (wordComparison, error) {
	before, err := readWordContent(opt.paths[0], defaultContentLimits())
	if err != nil {
		return wordComparison{}, err
	}
	after, err := readWordContent(opt.paths[1], defaultContentLimits())
	if err != nil {
		return wordComparison{}, err
	}
	scope := fmt.Sprintf("word-diff-v2/%s/%s/%s/%t", before.digest, after.digest, opt.section, opt.excerpts)
	revision := fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))
	if opt.revision != "" && opt.revision != revision {
		return wordComparison{}, errWordChanged
	}
	result := wordChanges(before, after, opt, standardAlignmentBudget())
	result.Revision = revision
	return result, nil
}

func wordCompareCommand(args []string, stdout, stderr io.Writer) int {
	opt, ok := parseWordDiff(args)
	if !ok {
		fmt.Fprintln(stderr, wordDiffUsage)
		return 2
	}
	result, err := compareWordFiles(opt)
	if err != nil {
		// The XML decoder, OS and ZIP reader can echo input contents or
		// paths. Route only recognized, fixed diagnostics to the caller.
		message := errWordContent
		for _, known := range []error{errCheckLimitExceeded, errWordChanged, errWordStructure} {
			if errors.Is(err, known) {
				message = known
				break
			}
		}
		fmt.Fprintln(stderr, message)
		return 1
	}
	if opt.offset > 0 && opt.offset >= result.Matches {
		fmt.Fprintln(stderr, "offset is past the last matching paragraph change")
		return 2
	}
	return printJSON(stdout, stderr, result)
}
