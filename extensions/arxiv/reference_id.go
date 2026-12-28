package main

import (
	"strconv"
	"strings"
)

type referenceID struct {
	base    string
	version int
}

func (id referenceID) String() string {
	if id.version == 0 {
		return id.base
	}
	return id.base + "v" + strconv.Itoa(id.version)
}

func splitReference(raw string) (referenceID, bool) {
	if !validID(raw) {
		return referenceID{}, false
	}
	id := referenceID{base: raw}
	// An archive name can contain a v, including solv-int.
	if i := strings.LastIndexByte(raw, 'v'); i > strings.LastIndexAny(raw, "./") {
		version, err := strconv.ParseUint(raw[i+1:], 10, 31)
		if err != nil || version == 0 || raw[i+1] == '0' {
			return referenceID{}, false
		}
		id.base = raw[:i]
		id.version = int(version)
	}
	return id, true
}

func sameReference(requested, actual string) bool {
	want, ok := splitReference(requested)
	got, valid := splitReference(actual)
	return ok && valid && want.base == got.base && (want.version == 0 || want.version == got.version)
}

func normalizeReference(raw string) (referenceID, bool) {
	value := strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(value, "https://arxiv.org/abs/"):
		value = strings.TrimPrefix(value, "https://arxiv.org/abs/")
	case strings.HasPrefix(value, "arXiv:"):
		value = strings.TrimPrefix(value, "arXiv:")
	}
	id, ok := splitReference(value)
	if !ok {
		return referenceID{}, false
	}
	// Accept the modern and older archive forms. Check month and
	// sequence width here so bad references need no network request.
	digits := id.base
	if _, suffix, legacy := strings.Cut(id.base, "/"); legacy {
		digits = suffix
		if digits[4:] == "000" {
			return referenceID{}, false
		}
	} else {
		date := digits[:4]
		serial := digits[5:]
		if date < "0704" || date < "1501" && len(serial) != 4 || date >= "1501" && len(serial) != 5 ||
			strings.Trim(serial, "0") == "" {
			return referenceID{}, false
		}
	}
	if digits[2:4] < "01" || digits[2:4] > "12" {
		return referenceID{}, false
	}
	return id, true
}
