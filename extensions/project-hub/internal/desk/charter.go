package desk

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

const verifyPath = ".claude/skills/verify/SKILL.md"
const charterFields = "north_star product_doc design_doc security_doc verify_skill"

type CharterView struct {
	NorthStar  string       `json:"north_star"`
	ReadyCount int          `json:"ready_count"`
	TotalCount int          `json:"total_count"`
	Docs       []CharterDoc `json:"docs"`
}

type CharterDoc struct {
	Kind      string  `json:"kind"`
	Title     string  `json:"title"`
	Path      string  `json:"path"`
	Exists    bool    `json:"exists"`
	Readable  bool    `json:"readable"`
	Summary   string  `json:"summary"`
	Body      *string `json:"body,omitempty"`
	UpdatedAt string  `json:"updated_at"`
}

func charterConfig(p store.Profile) store.CharterConfig {
	if p.Charter != nil {
		return *p.Charter
	}
	return store.CharterConfig{}
}

func patchCharter(p *store.Profile, a args) {
	c := charterConfig(*p)
	for k, dst := range map[string]*string{"north_star": &c.NorthStar, "product_doc": &c.ProductDoc, "design_doc": &c.DesignDoc, "security_doc": &c.SecurityDoc, "verify_skill": &c.VerifySkill} {
		if val, ok := a[k]; ok {
			*dst = strings.TrimSpace(val)
		}
	}
	if c == (store.CharterConfig{}) {
		p.Charter = nil
	} else {
		p.Charter = &c
	}
}

func hasTraversal(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

func safeDocument(rel string) bool {
	if !filepath.IsLocal(rel) || hasTraversal(rel) {
		return false
	}
	rel = strings.ToLower(rel)
	for _, s := range []string{".env", "secret", "token", "cred", "key"} {
		if strings.Contains(rel, s) {
			return false
		}
	}
	return filepath.Ext(rel) == ".md" || filepath.Ext(rel) == ".txt"
}

// Validate the raw path first, then the resolved file; open via a directory handle to prevent TOCTOU symlink escapes outside the root.
func readDocument(dir, path string, body bool) (doc CharterDoc) {
	if !filepath.IsAbs(dir) || hasTraversal(dir) || hasTraversal(path) {
		return
	}
	dir = filepath.Clean(dir)
	root, err := filepath.EvalSymlinks(dir)
	if err != nil || root == string(filepath.Separator) {
		return
	}
	rel := filepath.Clean(path)
	if filepath.IsAbs(rel) {
		rel, err = filepath.Rel(dir, rel)
	}
	if err != nil || !safeDocument(rel) {
		return
	}
	real, err := filepath.EvalSymlinks(filepath.Join(root, rel))
	if err != nil {
		return
	}
	rel, err = filepath.Rel(root, real)
	if err != nil || !safeDocument(rel) {
		return
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer r.Close()
	info, err := r.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	doc.Exists = true
	doc.UpdatedAt = info.ModTime().UTC().Format(time.RFC3339)
	f, err := r.Open(rel)
	if err != nil {
		return
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, 16<<10))
	if err != nil {
		return
	}
	text := strings.ToValidUTF8(string(data), "")
	doc.Readable = true
	if body {
		doc.Body = &text
	}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(line, "#"))
		if line != "" && line != "---" {
			doc.Summary = clip(line, 100)
			break
		}
	}
	return
}

func charterView(p store.Profile, body bool) CharterView {
	c := charterConfig(p)
	v := CharterView{NorthStar: c.NorthStar}
	add := func(kind, title, path string) {
		var doc CharterDoc
		for _, dir := range p.Dirs {
			if _, part, ok := strings.Cut(dir, ":"); ok && !filepath.IsAbs(dir) {
				dir = part
			}
			candidate := readDocument(dir, path, body)
			if candidate.Exists {
				doc = candidate
			}
			if doc.Readable {
				break
			}
		}
		doc.Path, doc.Title, doc.Kind = path, title, kind
		if doc.Readable {
			v.ReadyCount++
		}
		v.Docs = append(v.Docs, doc)
	}
	add("product_doc", "产品原则", first(c.ProductDoc, "docs/PRODUCT.md"))
	add("design_doc", "设计原则", first(c.DesignDoc, "docs/DESIGN.md"))
	add("security_doc", "威胁模型", first(c.SecurityDoc, "docs/SECURITY.md"))
	add("verify_skill", "端到端自验", first(c.VerifySkill, verifyPath))
	if c.NorthStar != "" {
		add("north_star", "北极星", c.NorthStar)
	}
	v.TotalCount = len(v.Docs)
	return v
}
