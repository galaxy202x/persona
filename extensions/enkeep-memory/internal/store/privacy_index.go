package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

const (
	PrivacyIndexVersion                               = 2
	PrivacyIndexFilename                              = "privacy-index.bin"
	privRelFlagWM, privRelFlagMerged, privRelFlagTomb = byte(1), byte(2), byte(4)
)

type (
	idHash128 [16]byte
	tierKind  struct {
		T entry.PrivacyTier
		K entry.SourceKind
	}
	hashEntry struct {
		H    idHash128
		T, K byte
	}
	coldRelNode struct {
		H, Merged  idHash128
		Start, Len uint32
		Flags      byte
	}
	coldBinHdr struct {
		Magic                          [4]byte
		Ver, RV, FPLen, NK, NM, NS, NR uint32
		Gen                            uint64
	}
	discardJSON   struct{}
	coldPrivEntry struct {
		entry.Entry
		Evidence, Claims, Scopes, Impact, Leverage discardJSON
		MemberSummary                              discardJSON `json:"member_summary"`
		ActiveDays                                 discardJSON `json:"active_days"`
	}
)

func (*discardJSON) UnmarshalJSON([]byte) error { return nil }

func hashEntryID(id string) (h idHash128) {
	sum := sha256.Sum256([]byte(id))
	copy(h[:], sum[:16])
	return h
}
func hasSortedHash(hashes []idHash128, h idHash128) bool {
	i := sort.Search(len(hashes), func(i int) bool { return bytes.Compare(hashes[i][:], h[:]) >= 0 })
	return i < len(hashes) && hashes[i] == h
}
func sortCompactHashes(hs []idHash128) []idHash128 {
	slices.SortFunc(hs, func(a, b idHash128) int { return bytes.Compare(a[:], b[:]) })
	return slices.Compact(hs)
}
func coldGenOf(st *State) uint64 {
	if st != nil && st.coldStore != nil && st.coldStore.Manifest() != nil {
		return st.coldStore.Manifest().Generation
	}
	return 0
}

type ColdPrivacyIndex struct {
	Version, RelabelVersion int
	ColdGeneration          uint64
	SpaceDomainsHash        string
	Known, RelMembers       []idHash128
	Special                 []hashEntry
	RelNodes                []coldRelNode
}

var tierByCode = [4]entry.PrivacyTier{entry.PrivacyUnset, entry.PrivacyWorkOrGeneral, entry.PrivacyOwnerLife, entry.PrivacyOwnerHealth}

func (c *ColdPrivacyIndex) Matches(rv int, coldGen uint64, fp string) bool {
	return c != nil && c.Version == PrivacyIndexVersion && c.RelabelVersion == rv && c.ColdGeneration == coldGen && c.SpaceDomainsHash == fp
}
func (c *ColdPrivacyIndex) Save(dir string) error {
	if c == nil || dir == "" {
		return nil
	}
	var buf bytes.Buffer
	buf.Grow(48 + len(c.SpaceDomainsHash) + (len(c.Known)+len(c.RelMembers))*16 + len(c.Special)*18 + len(c.RelNodes)*41)
	_ = binary.Write(&buf, binary.LittleEndian, coldBinHdr{[4]byte{'E', 'K', 'P', 'I'}, uint32(c.Version), uint32(c.RelabelVersion), uint32(len(c.SpaceDomainsHash)), uint32(len(c.Known)), uint32(len(c.RelMembers)), uint32(len(c.Special)), uint32(len(c.RelNodes)), c.ColdGeneration})
	buf.WriteString(c.SpaceDomainsHash)
	for _, hs := range [][]idHash128{c.Known, c.RelMembers} {
		for i := range hs {
			buf.Write(hs[i][:])
		}
	}
	_ = binary.Write(&buf, binary.LittleEndian, c.Special)
	_ = binary.Write(&buf, binary.LittleEndian, c.RelNodes)
	sum := sha256.Sum256(buf.Bytes())
	buf.Write(sum[:8])
	return writeAtomic(filepath.Join(dir, PrivacyIndexFilename), buf.Bytes())
}
func LoadColdPrivacyIndex(dir string) (*ColdPrivacyIndex, error) {
	raw, err := os.ReadFile(filepath.Join(dir, PrivacyIndexFilename))
	if err != nil {
		return nil, err
	}
	var h coldBinHdr
	if len(raw) < 48 {
		return nil, fmt.Errorf("invalid cold privacy index")
	}
	payload, sum := raw[:len(raw)-8], raw[len(raw)-8:]
	want := sha256.Sum256(payload)
	if !bytes.Equal(sum, want[:8]) || binary.Read(bytes.NewReader(payload[:40]), binary.LittleEndian, &h) != nil || string(h.Magic[:]) != "EKPI" || int(h.Ver) != PrivacyIndexVersion || 40+uint64(h.FPLen)+(uint64(h.NK)+uint64(h.NM))*16+uint64(h.NS)*18+uint64(h.NR)*41 != uint64(len(payload)) {
		return nil, fmt.Errorf("invalid cold privacy index")
	}
	c := &ColdPrivacyIndex{Version: PrivacyIndexVersion, RelabelVersion: int(int32(h.RV)), ColdGeneration: h.Gen, SpaceDomainsHash: string(payload[40 : 40+h.FPLen]), Known: make([]idHash128, h.NK), RelMembers: make([]idHash128, h.NM), Special: make([]hashEntry, h.NS), RelNodes: make([]coldRelNode, h.NR)}
	o := int(40 + h.FPLen)
	for _, hs := range [][]idHash128{c.Known, c.RelMembers} {
		for i := range hs {
			o += copy(hs[i][:], payload[o:o+16])
		}
	}
	r := bytes.NewReader(payload[o:])
	if binary.Read(r, binary.LittleEndian, c.Special) != nil || binary.Read(r, binary.LittleEndian, c.RelNodes) != nil ||
		slices.ContainsFunc(c.Special, func(s hashEntry) bool {
			return s.T >= 4 || (s.K != byte(entry.SourceNormal) && s.K != byte(entry.SourceTombstone))
		}) ||
		slices.ContainsFunc(c.RelNodes, func(n coldRelNode) bool { return uint64(n.Start)+uint64(n.Len) > uint64(h.NM) }) {
		return nil, fmt.Errorf("corrupt cold privacy index")
	}
	return c, nil
}
func (c *ColdPrivacyIndex) addEntry(e *entry.Entry, explicit map[string]string) {
	if e == nil || e.ID == "" {
		return
	}
	h := hashEntryID(e.ID)
	own, _ := entry.ClassifyEntryOwn(e, c.RelabelVersion, explicit)
	tc := byte(max(slices.Index(tierByCode[:], own), 0))
	var flags byte
	var merged idHash128
	if entry.IsWorkMethodFacet(e.Facet) {
		flags |= privRelFlagWM
	}
	if mi := entry.BaseEntryID(e.MergedInto); mi != "" && mi != e.ID {
		merged, flags = hashEntryID(mi), flags|privRelFlagMerged
	}
	if entry.IsUnknownBackingEntry(e) {
		flags |= privRelFlagTomb
		c.Special = append(c.Special, hashEntry{h, tc, byte(entry.SourceTombstone)})
	} else if c.Known = append(c.Known, h); own != entry.PrivacyWorkOrGeneral && own.Valid() {
		c.Special = append(c.Special, hashEntry{h, tc, byte(entry.SourceNormal)})
	}
	start := uint32(len(c.RelMembers))
	for _, raw := range e.Members {
		if mid := entry.BaseEntryID(raw); mid != "" && mid != e.ID {
			c.RelMembers = append(c.RelMembers, hashEntryID(mid))
		}
	}
	if mLen := uint32(len(c.RelMembers)) - start; flags&privRelFlagMerged != 0 || mLen > 0 {
		c.RelNodes = append(c.RelNodes, coldRelNode{h, merged, start, mLen, flags})
	}
}

func BuildColdPrivacyIndex(st *State, explicit map[string]string) (*ColdPrivacyIndex, error) {
	c := &ColdPrivacyIndex{Version: PrivacyIndexVersion, SpaceDomainsHash: entry.SpaceDomainsFingerprint(explicit)}
	if st == nil || st.coldStore == nil {
		return c, nil
	}
	c.RelabelVersion, c.ColdGeneration = st.DomainRelabelVersion, coldGenOf(st)
	var err error
	if cs, ok := st.coldStore.(*segColdStore); ok && cs.man != nil {
		var rec coldPrivEntry
		n := 0
		err = cs.streamSegment(coldKindEntries, false, func(line []byte) error {
			rec = coldPrivEntry{}
			if uerr := json.Unmarshal(line, &rec); uerr != nil {
				return uerr
			}
			c.addEntry(&rec.Entry, explicit)
			if n++; n&2047 == 0 {
				runtime.GC()
			}
			return nil
		})
		if n > 2048 {
			runtime.GC()
		}
	} else {
		err = st.coldStore.StreamEntries(func(e *entry.Entry) error { c.addEntry(e, explicit); return nil })
	}
	c.Known = sortCompactHashes(c.Known)
	return c, err
}

// PrivacyIndex is the immutable in-memory hot+cold privacy index attached to a State snapshot.
type PrivacyIndex struct {
	Explicit map[string]string
	cold     *ColdPrivacyIndex
	hotKnown []idHash128
	special  map[idHash128]tierKind
}
type privRelNode struct {
	h, merged idHash128
	tier      entry.PrivacyTier
	flags     byte
	members   []idHash128
}

func (idx *PrivacyIndex) Empty() bool {
	return idx == nil || (len(idx.hotKnown) == 0 && len(idx.special) == 0 && (idx.cold == nil || (len(idx.cold.Known) == 0 && len(idx.cold.Special) == 0)))
}
func (idx *PrivacyIndex) lookupHash(h idHash128) (entry.PrivacyTier, entry.SourceKind) {
	if tk, ok := idx.special[h]; ok {
		return tk.T, tk.K
	}
	if hasSortedHash(idx.hotKnown, h) || (idx.cold != nil && hasSortedHash(idx.cold.Known, h)) {
		return entry.PrivacyWorkOrGeneral, entry.SourceNormal
	}
	return entry.PrivacyOwnerLife, entry.SourceMissing
}
func (idx *PrivacyIndex) Lookup(rawID string) (entry.PrivacyTier, entry.SourceKind) {
	if id := entry.BaseEntryID(rawID); !idx.Empty() && id != "" {
		return idx.lookupHash(hashEntryID(id))
	}
	return entry.PrivacyOwnerLife, entry.SourceMissing
}

func BuildPrivacyIndexFromCold(st *State, cold *ColdPrivacyIndex, explicit map[string]string) *PrivacyIndex {
	if st == nil {
		return &PrivacyIndex{}
	}
	hot, hotSet := ColdPrivacyIndex{RelabelVersion: st.DomainRelabelVersion}, make(map[idHash128]struct{}, len(st.Entries))
	for _, e := range st.Entries {
		if e != nil && e.ID != "" {
			hotSet[hashEntryID(e.ID)] = struct{}{}
			hot.addEntry(e, explicit)
		}
	}
	special := make(map[idHash128]tierKind, len(hot.Special)+256)
	var nodes []privRelNode
	for li, layer := range []*ColdPrivacyIndex{&hot, cold} {
		if layer == nil {
			continue
		}
		for _, he := range layer.Special {
			if _, ok := hotSet[he.H]; li == 0 || !ok {
				special[he.H] = tierKind{tierByCode[he.T], entry.SourceKind(he.K)}
			}
		}
		for _, cn := range layer.RelNodes {
			if _, ok := hotSet[cn.H]; li == 1 && ok {
				continue
			}
			tier := entry.PrivacyWorkOrGeneral
			if tk, ok := special[cn.H]; ok {
				tier = tk.T
			}
			nodes = append(nodes, privRelNode{cn.H, cn.Merged, tier, cn.Flags, layer.RelMembers[cn.Start : cn.Start+cn.Len]})
		}
	}
	idx := &PrivacyIndex{Explicit: explicit, cold: cold, hotKnown: sortCompactHashes(hot.Known), special: special}
	if len(nodes) > 0 {
		propagatePrivacyGraph(idx, nodes)
	}
	return idx
}

func propagatePrivacyGraph(idx *PrivacyIndex, nodes []privRelNode) {
	const lmWork, lmLife, lmHealth, lmMissing, lmTomb byte = 1, 2, 4, 8, 16
	nodeIdx := make(map[idHash128]int, len(nodes))
	for i := range nodes {
		nodeIdx[nodes[i].h] = i
	}
	memBit := func(t entry.PrivacyTier, tomb, missing, workOK bool) byte {
		if missing {
			return lmMissing
		} else if t == entry.PrivacyOwnerHealth {
			return lmHealth
		} else if t == entry.PrivacyOwnerLife {
			return lmLife
		} else if tomb {
			return lmTomb
		} else if workOK {
			return lmWork
		}
		return 0
	}
	setTier := func(i int, next entry.PrivacyTier) bool {
		if next == nodes[i].tier {
			return false
		}
		k := entry.SourceNormal
		if nodes[i].flags&privRelFlagTomb != 0 {
			k = entry.SourceTombstone
		}
		nodes[i].tier, idx.special[nodes[i].h] = next, tierKind{next, k}
		return true
	}
	leafMask, childIdx, mergedIdx := make([]byte, len(nodes)), make([][]int, len(nodes)), make([]int, len(nodes))
	for i := range nodes {
		mergedIdx[i] = -1
		if nodes[i].flags&privRelFlagMerged != 0 {
			if ci, ok := nodeIdx[nodes[i].merged]; ok {
				mergedIdx[i] = ci
			} else if mt, mk := idx.lookupHash(nodes[i].merged); mk != entry.SourceNormal {
				setTier(i, entry.MaxPrivacyTier(nodes[i].tier, entry.MaxPrivacyTier(mt, entry.PrivacyOwnerLife)))
			} else {
				setTier(i, entry.MaxPrivacyTier(nodes[i].tier, mt))
			}
		}
		for _, mh := range nodes[i].members {
			if ci, ok := nodeIdx[mh]; ok {
				childIdx[i] = append(childIdx[i], ci)
			} else {
				mt, mk := idx.lookupHash(mh)
				leafMask[i] |= memBit(mt, mk == entry.SourceTombstone, mk == entry.SourceMissing, true)
			}
		}
	}
	supported := make([]bool, len(nodes))
	isWork := func(i int) bool {
		return nodes[i].flags&privRelFlagTomb == 0 && nodes[i].tier == entry.PrivacyWorkOrGeneral
	}
	for iter := 0; iter <= len(nodes)*2; iter++ {
		for i := range nodes {
			supported[i] = isWork(i) && (len(nodes[i].members) == 0 || leafMask[i]&lmWork != 0)
		}
		for sc := true; sc; {
			sc = false
			for i := range nodes {
				if !supported[i] && isWork(i) && slices.ContainsFunc(childIdx[i], func(ci int) bool { return supported[ci] }) {
					supported[i], sc = true, true
				}
			}
		}
		changed := false
		for i := range nodes {
			n, next := &nodes[i], nodes[i].tier
			if mi := mergedIdx[i]; mi >= 0 {
				mt := nodes[mi].tier
				if nodes[mi].flags&privRelFlagTomb != 0 {
					mt = entry.MaxPrivacyTier(mt, entry.PrivacyOwnerLife)
				}
				next = entry.MaxPrivacyTier(next, mt)
			}
			if len(n.members) > 0 && next != entry.PrivacyOwnerHealth {
				m := leafMask[i]
				for _, ci := range childIdx[i] {
					m |= memBit(nodes[ci].tier, nodes[ci].flags&privRelFlagTomb != 0, false, supported[ci])
				}
				if m&lmHealth != 0 {
					next = entry.PrivacyOwnerHealth
				} else if next == entry.PrivacyWorkOrGeneral && (m&lmMissing != 0 || (m&lmLife != 0 && !(n.flags&privRelFlagWM != 0 && m&lmWork != 0)) || (m&lmTomb != 0 && m&lmWork == 0)) {
					next = entry.PrivacyOwnerLife
				}
			}
			changed = setTier(i, next) || changed
		}
		if !changed {
			break
		}
	}
}

func (s *Store) refreshPrivacyIndexLocked() error {
	if s == nil || s.S == nil {
		return nil
	}
	exp, fp, cg, rv := s.privacyExplicit, entry.SpaceDomainsFingerprint(s.privacyExplicit), coldGenOf(s.S), s.S.DomainRelabelVersion
	if cg == 0 || s.S.coldStore == nil {
		s.coldPrivacyIdx = nil
	} else if !s.coldPrivacyIdx.Matches(rv, cg, fp) {
		if loaded, err := LoadColdPrivacyIndex(s.Dir); s.Dir != "" && err == nil && loaded.Matches(rv, cg, fp) {
			s.coldPrivacyIdx = loaded
		} else if built, err := BuildColdPrivacyIndex(s.S, exp); err != nil {
			s.coldPrivacyIdx = nil
			s.S.privacyIdx = nil
			log.Printf("enkeep-memory: privacy index refresh failed: %v", err)
			return err
		} else {
			s.coldPrivacyIdx = built
			if s.Dir != "" && !s.NoEvents {
				_ = built.Save(s.Dir)
			}
		}
	}
	s.S.privacyIdx = BuildPrivacyIndexFromCold(s.S, s.coldPrivacyIdx, exp)
	return nil
}
func (s *Store) EnsurePrivacyIndex(explicit map[string]string) (*PrivacyIndex, error) {
	if s == nil || s.S == nil {
		return nil, nil
	}
	s.privacyExplicit = maps.Clone(explicit)
	err := s.refreshPrivacyIndexLocked()
	return s.S.privacyIdx, err
}
