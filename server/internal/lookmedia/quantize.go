package lookmedia

import (
	"cmp"
	"image"
	"image/color"
	"slices"
)

type colorBucket struct {
	key            uint32
	sr, sg, sb, sa int64
	count          int64
	r, g, b, a     uint8
}

func quantizeBucketKey(r, g, b, a uint8) uint32 {
	key := uint32(r&0xFC)<<24 | uint32(g&0xFC)<<16 | uint32(b&0xFC)<<8 | uint32(a&0xFC)
	if a == 255 {
		// Low 2 bits of (a & 0xFC) are always 0; keep fully opaque pixels in a distinct bucket from a=252..254.
		key |= 1
	}
	return key
}

// quantizeSharedPalette converts all RGBA frames to a single shared 256-color palette (preserving alpha), using
// exact colors when <= palette capacity and median-cut quantization across all frames otherwise so colors stay
// consistent without per-frame flicker.
func quantizeSharedPalette(frames []Frame) []*image.Paletted {
	// Collect exact RGBA counts first; if distinct colors exceed palette capacity, fold into top-6-bit buckets
	// while retaining exact channel sums so opaque alpha (255) and bright colors never truncate darker.
	exactMode := true
	hasTransparent := false
	hist := make(map[uint32]*colorBucket, 512)
	addSample := func(key uint32, sr, sg, sb, sa, cnt int64) {
		cb := hist[key]
		if cb == nil {
			cb = &colorBucket{key: key}
			hist[key] = cb
		}
		cb.sr += sr
		cb.sg += sg
		cb.sb += sb
		cb.sa += sa
		cb.count += cnt
	}
	foldToBuckets := func() {
		folded := make(map[uint32]*colorBucket, len(hist))
		for _, cb := range hist {
			r := uint8((cb.sr + cb.count/2) / cb.count)
			g := uint8((cb.sg + cb.count/2) / cb.count)
			b := uint8((cb.sb + cb.count/2) / cb.count)
			a := uint8((cb.sa + cb.count/2) / cb.count)
			bk := quantizeBucketKey(r, g, b, a)
			dst := folded[bk]
			if dst == nil {
				dst = &colorBucket{key: bk}
				folded[bk] = dst
			}
			dst.sr += cb.sr
			dst.sg += cb.sg
			dst.sb += cb.sb
			dst.sa += cb.sa
			dst.count += cb.count
		}
		hist = folded
		exactMode = false
	}

	for _, f := range frames {
		b := f.img.Bounds()
		w, h := b.Dx(), b.Dy()
		pix := f.img.Pix
		for y := range h {
			row := f.img.PixOffset(b.Min.X, b.Min.Y+y)
			for x := range w {
				off := row + x*4
				a := pix[off+3]
				if a == 0 {
					hasTransparent = true
					continue
				}
				r, g, bl := unpremulByte(pix[off], a), unpremulByte(pix[off+1], a), unpremulByte(pix[off+2], a)
				var key uint32
				if exactMode {
					key = uint32(r)<<24 | uint32(g)<<16 | uint32(bl)<<8 | uint32(a)
				} else {
					key = quantizeBucketKey(r, g, bl, a)
				}
				addSample(key, int64(r), int64(g), int64(bl), int64(a), 1)
				if exactMode && len(hist) > 256 {
					foldToBuckets()
				}
			}
		}
	}

	maxBuckets := 256
	firstColorIdx := 0
	pal := make(color.Palette, 0, 256)
	if hasTransparent || len(hist) == 0 {
		// Reserve index 0 for fully transparent pixels whenever any frame uses full transparency (or has no pixels).
		pal = append(pal, color.NRGBA{0, 0, 0, 0})
		maxBuckets = 255
		firstColorIdx = 1
	}
	if exactMode && len(hist) > maxBuckets {
		foldToBuckets()
	}

	entries := make([]colorBucket, 0, len(hist))
	for _, cb := range hist {
		cb.r = uint8((cb.sr + cb.count/2) / cb.count)
		cb.g = uint8((cb.sg + cb.count/2) / cb.count)
		cb.b = uint8((cb.sb + cb.count/2) / cb.count)
		cb.a = uint8((cb.sa + cb.count/2) / cb.count)
		entries = append(entries, *cb)
	}
	slices.SortFunc(entries, func(a, b colorBucket) int { return cmp.Compare(a.key, b.key) })

	if len(entries) > 0 {
		var buckets [][]colorBucket
		if len(entries) <= maxBuckets {
			buckets = make([][]colorBucket, len(entries))
			for i := range entries {
				buckets[i] = entries[i : i+1]
			}
		} else {
			buckets = [][]colorBucket{entries}
			for len(buckets) < maxBuckets {
				bestIdx := -1
				bestScore := int64(0)
				bestCh := 0
				for i, b := range buckets {
					if len(b) < 2 {
						continue
					}
					ch, spread := widestChannel(b)
					if spread == 0 {
						continue
					}
					score := int64(spread) * int64(len(b))
					if score > bestScore {
						bestScore = score
						bestIdx = i
						bestCh = ch
					}
				}
				if bestIdx < 0 {
					break
				}
				b := buckets[bestIdx]
				slices.SortFunc(b, func(x, y colorBucket) int {
					if c := cmp.Compare(channelVal(x, bestCh), channelVal(y, bestCh)); c != 0 {
						return c
					}
					return cmp.Compare(x.key, y.key)
				})
				var total int64
				for _, c := range b {
					total += c.count
				}
				half := total / 2
				var acc int64
				split := 1
				for i, c := range b {
					acc += c.count
					if acc >= half && i > 0 {
						split = i
						break
					}
				}
				if split >= len(b) {
					split = len(b) / 2
				}
				left := b[:split]
				right := b[split:]
				buckets[bestIdx] = left
				buckets = append(buckets, right)
			}
		}
		for _, b := range buckets {
			var sr, sg, sb, sa, tot int64
			for _, c := range b {
				sr += c.sr
				sg += c.sg
				sb += c.sb
				sa += c.sa
				tot += c.count
			}
			if tot > 0 {
				pal = append(pal, color.NRGBA{
					R: uint8((sr + tot/2) / tot),
					G: uint8((sg + tot/2) / tot),
					B: uint8((sb + tot/2) / tot),
					A: uint8((sa + tot/2) / tot),
				})
			}
		}
	}

	// Precompute NRGBA entries for fast distance lookup.
	pr := make([]int, len(pal))
	pg := make([]int, len(pal))
	pb := make([]int, len(pal))
	pa := make([]int, len(pal))
	for i, c := range pal {
		nc := color.NRGBAModel.Convert(c).(color.NRGBA)
		pr[i], pg[i], pb[i], pa[i] = int(nc.R), int(nc.G), int(nc.B), int(nc.A)
	}

	// Exact 32-bit RGBA cache prevents scan-order aliasing between nearby opaque and translucent colors.
	cache := make(map[uint32]uint8, 4096)
	nearest := func(r, g, b, a uint8) uint8 {
		if a == 0 {
			return 0
		}
		key := uint32(r)<<24 | uint32(g)<<16 | uint32(b)<<8 | uint32(a)
		if idx, ok := cache[key]; ok {
			return idx
		}
		ri, gi, bi, ai := int(r), int(g), int(b), int(a)
		best := uint8(firstColorIdx)
		bestDist := 1 << 30
		for i := firstColorIdx; i < len(pal); i++ {
			dr := ri - pr[i]
			dg := gi - pg[i]
			db := bi - pb[i]
			da := ai - pa[i]
			d := dr*dr + dg*dg + db*db + da*da*2
			if d < bestDist {
				bestDist = d
				best = uint8(i)
				if d == 0 {
					break
				}
			}
		}
		if len(cache) < 65536 {
			cache[key] = best
		}
		return best
	}

	out := make([]*image.Paletted, len(frames))
	for fi, f := range frames {
		b := f.img.Bounds()
		w, h := b.Dx(), b.Dy()
		dst := image.NewPaletted(image.Rect(0, 0, w, h), pal)
		pix := f.img.Pix
		for y := range h {
			srcRow := f.img.PixOffset(b.Min.X, b.Min.Y+y)
			dstRow := y * dst.Stride
			for x := range w {
				off := srcRow + x*4
				a := pix[off+3]
				if a == 0 {
					dst.Pix[dstRow+x] = 0
					continue
				}
				dst.Pix[dstRow+x] = nearest(
					unpremulByte(pix[off], a),
					unpremulByte(pix[off+1], a),
					unpremulByte(pix[off+2], a),
					a,
				)
			}
		}
		out[fi] = dst
	}
	return out
}

func unpremulByte(c, a uint8) uint8 {
	if a == 255 {
		return c
	}
	if a == 0 {
		return 0
	}
	v := (int(c)*255 + int(a)/2) / int(a)
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func channelVal(c colorBucket, ch int) uint8 {
	switch ch {
	case 0:
		return c.r
	case 1:
		return c.g
	case 2:
		return c.b
	default:
		return c.a
	}
}

func widestChannel(b []colorBucket) (int, int) {
	mins := [4]uint8{255, 255, 255, 255}
	maxs := [4]uint8{0, 0, 0, 0}
	for _, c := range b {
		vs := [4]uint8{c.r, c.g, c.b, c.a}
		for ch := range 4 {
			if vs[ch] < mins[ch] {
				mins[ch] = vs[ch]
			}
			if vs[ch] > maxs[ch] {
				maxs[ch] = vs[ch]
			}
		}
	}
	bestCh, bestSpread := 0, 0
	for ch := range 4 {
		if sp := int(maxs[ch]) - int(mins[ch]); sp > bestSpread {
			bestSpread = sp
			bestCh = ch
		}
	}
	return bestCh, bestSpread
}
