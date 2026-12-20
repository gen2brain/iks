package iks

import (
	"math"

	"github.com/gen2brain/iks/internal/proto"
)

func toARGB(depth uint8, v uint32) uint32 {
	switch depth {
	case 32:
		return v
	case 24:
		return v | 0xff000000
	case 8:
		return v << 24
	case 4:
		return v & 0xf * 0x11 << 24
	}

	if v&1 != 0 {
		return 0xff000000
	}

	return 0
}

func fromARGB(depth uint8, v uint32) uint32 {
	switch depth {
	case 32:
		return v
	case 24:
		return v & 0xffffff
	case 8:
		return v >> 24
	case 4:
		return v >> 28
	}

	return v >> 31
}

func mul8(a, b uint32) uint32 {
	t := a*b + 0x80
	return (t + t>>8) >> 8
}

func scale(p, a uint32) uint32 {
	const pair = 0x00ff00ff

	lo := (p&pair)*a + 0x00800080
	hi := (p>>8&pair)*a + 0x00800080

	return (lo+lo>>8&pair)>>8&pair | (hi+hi>>8&pair)&^pair
}

func scaleEach(p, m uint32) uint32 {
	return mul8(p>>24, m>>24)<<24 | mul8(p>>16&0xff, m>>16&0xff)<<16 | mul8(p>>8&0xff, m>>8&0xff)<<8 | mul8(p&0xff, m&0xff)
}

func addEach(a, b uint32) uint32 {
	const pair = 0x00ff00ff

	lo := a&pair + b&pair
	hi := a>>8&pair + b>>8&pair
	lo |= 0x01000100 - lo>>8&pair
	hi |= 0x01000100 - hi>>8&pair

	return lo&pair | hi&pair<<8
}

const (
	factorZero = iota
	factorOne
	factorOut
	factorIn
)

var porterDuff = [13][2]uint8{
	proto.RenderPictOpClear:       {factorZero, factorZero},
	proto.RenderPictOpSrc:         {factorOne, factorZero},
	proto.RenderPictOpDst:         {factorZero, factorOne},
	proto.RenderPictOpOver:        {factorOne, factorOut},
	proto.RenderPictOpOverReverse: {factorOut, factorOne},
	proto.RenderPictOpIn:          {factorIn, factorZero},
	proto.RenderPictOpInReverse:   {factorZero, factorIn},
	proto.RenderPictOpOut:         {factorOut, factorZero},
	proto.RenderPictOpOutReverse:  {factorZero, factorOut},
	proto.RenderPictOpAtop:        {factorIn, factorOut},
	proto.RenderPictOpAtopReverse: {factorOut, factorIn},
	proto.RenderPictOpXor:         {factorOut, factorOut},
	proto.RenderPictOpAdd:         {factorOne, factorOne},
}

func validOp(op uint8) bool {
	switch {
	case op <= proto.RenderPictOpSaturate:
	case op >= proto.RenderPictOpDisjointClear && op <= proto.RenderPictOpDisjointXor:
	case op >= proto.RenderPictOpConjointClear && op <= proto.RenderPictOpConjointXor:
	case op >= proto.RenderPictOpMultiply && op <= proto.RenderPictOpHSLLuminosity:
	default:
		return false
	}

	return true
}

func factor(kind, family uint8, own, other uint32) uint32 {
	switch kind {
	case factorZero:
		return 0
	case factorOne:
		return 255
	}

	in := kind == factorIn

	switch family {
	case 0:
		if in {
			return other
		}

		return 255 - other
	case 1:
		rest := 255 - other

		switch {
		case rest >= own && in:
			return 0
		case rest >= own:
			return 255
		case in:
			return 255 - rest*255/own
		}

		return rest * 255 / own
	}

	switch {
	case other >= own && in:
		return 255
	case other >= own:
		return 0
	case in:
		return other * 255 / own
	}

	return 255 - other*255/own
}

func operate(op uint8, s, sa, d uint32) uint32 {
	if op >= proto.RenderPictOpMultiply {
		return blend(op, s, sa, d)
	}

	family, kind := op>>4, op&15
	if op == proto.RenderPictOpSaturate {
		family, kind = 1, proto.RenderPictOpOverReverse
	}

	da := d >> 24
	fs := porterDuff[kind]

	var out uint32

	for shift := 0; shift < 32; shift += 8 {
		a := sa >> shift & 0xff
		v := ((s>>shift&0xff)*factor(fs[0], family, a, da) + (d>>shift&0xff)*factor(fs[1], family, da, a) + 127) / 255
		out |= min(v, 255) << shift
	}

	return out
}

type rgb [3]float64

func (c rgb) lum() float64 { return 0.3*c[0] + 0.59*c[1] + 0.11*c[2] }

func (c rgb) sat() float64 { return max(c[0], c[1], c[2]) - min(c[0], c[1], c[2]) }

func (c rgb) setLum(l float64) rgb {
	d := l - c.lum()
	c = rgb{c[0] + d, c[1] + d, c[2] + d}
	low, high := min(c[0], c[1], c[2]), max(c[0], c[1], c[2])

	for i := range c {
		if low < 0 && l != low {
			c[i] = l + (c[i]-l)*l/(l-low)
		}

		if high > 1 && high != l {
			c[i] = l + (c[i]-l)*(1-l)/(high-l)
		}
	}

	return c
}

func (c rgb) setSat(s float64) rgb {
	low, high := min(c[0], c[1], c[2]), max(c[0], c[1], c[2])
	if high == low {
		return rgb{}
	}

	for i := range c {
		c[i] = (c[i] - low) * s / (high - low)
	}

	return c
}

func separable(op uint8, cb, cs float64) float64 {
	switch op {
	case proto.RenderPictOpMultiply:
		return cb * cs
	case proto.RenderPictOpScreen:
		return cb + cs - cb*cs
	case proto.RenderPictOpOverlay:
		return separable(proto.RenderPictOpHardLight, cs, cb)
	case proto.RenderPictOpDarken:
		return min(cb, cs)
	case proto.RenderPictOpLighten:
		return max(cb, cs)
	case proto.RenderPictOpColorDodge:
		switch {
		case cb == 0:
			return 0
		case cs >= 1:
			return 1
		}

		return min(1, cb/(1-cs))
	case proto.RenderPictOpColorBurn:
		switch {
		case cb >= 1:
			return 1
		case cs <= 0:
			return 0
		}

		return 1 - min(1, (1-cb)/cs)
	case proto.RenderPictOpHardLight:
		if cs <= 0.5 {
			return cb * 2 * cs
		}

		return separable(proto.RenderPictOpScreen, cb, 2*cs-1)
	case proto.RenderPictOpSoftLight:
		if cs <= 0.5 {
			return cb - (1-2*cs)*cb*(1-cb)
		}

		d := math.Sqrt(cb)
		if cb <= 0.25 {
			d = ((16*cb-12)*cb + 4) * cb
		}

		return cb + (2*cs-1)*(d-cb)
	case proto.RenderPictOpDifference:
		return math.Abs(cb - cs)
	}

	return cb + cs - 2*cb*cs
}

func blend(op uint8, s, sa, d uint32) uint32 {
	da := float64(d>>24) / 255
	alpha := float64(s>>24) / 255

	var cs, cb, sc, dc, av rgb

	for i := range 3 {
		shift := 16 - 8*i
		sc[i], dc[i], av[i] = float64(s>>shift&0xff)/255, float64(d>>shift&0xff)/255, float64(sa>>shift&0xff)/255

		if av[i] > 0 {
			cs[i] = min(1, sc[i]/av[i])
		}

		if da > 0 {
			cb[i] = min(1, dc[i]/da)
		}
	}

	var mixed rgb

	switch op {
	case proto.RenderPictOpHSLHue:
		mixed = cs.setSat(cb.sat()).setLum(cb.lum())
	case proto.RenderPictOpHSLSaturation:
		mixed = cb.setSat(cs.sat()).setLum(cb.lum())
	case proto.RenderPictOpHSLColor:
		mixed = cs.setLum(cb.lum())
	case proto.RenderPictOpHSLLuminosity:
		mixed = cb.setLum(cs.lum())
	default:
		for i := range mixed {
			mixed[i] = separable(op, cb[i], cs[i])
		}
	}

	pack := func(v float64) uint32 { return uint32(min(1, max(0, v))*255 + 0.5) }
	out := pack(alpha+da-alpha*da) << 24

	for i := range 3 {
		out |= pack(av[i]*da*mixed[i]+sc[i]*(1-da)+dc[i]*(1-av[i])) << (16 - 8*i)
	}

	return out
}

func merge(op, depth uint8, dst, src, mask []uint32, component bool) {
	switch {
	case mask == nil && op == proto.RenderPictOpSrc:
		if depth == 32 {
			copy(dst, src)
			return
		}

		for i, s := range src {
			dst[i] = fromARGB(depth, s)
		}

		return
	case op == proto.RenderPictOpOver && !component:
		for i, s := range src {
			if mask != nil {
				switch m := mask[i] >> 24; m {
				case 0:
					continue
				case 255:
				default:
					s = scale(s, m)
				}
			}

			switch a := s >> 24; a {
			case 0:
				if s != 0 {
					dst[i] = fromARGB(depth, addEach(s, toARGB(depth, dst[i])))
				}
			case 255:
				dst[i] = fromARGB(depth, s)
			default:
				dst[i] = fromARGB(depth, addEach(s, scale(toARGB(depth, dst[i]), 255-a)))
			}
		}

		return
	}

	for i, s := range src {
		sa := s >> 24 * 0x01010101

		if mask != nil {
			m := mask[i]

			if component {
				sa = scaleEach(sa, m)
				s = scaleEach(s, m)
			} else {
				s = scale(s, m>>24)
				sa = s >> 24 * 0x01010101
			}
		}

		dst[i] = fromARGB(depth, operate(op, s, sa, toARGB(depth, dst[i])))
	}
}

func (pic *picture) origin() (ox, oy, width, height int) {
	if pic.win != nil {
		return pic.win.ox, pic.win.oy, int(pic.win.width), int(pic.win.height)
	}

	return 0, 0, pic.cv.width, pic.cv.height
}

func (pic *picture) pixel(x, y int) uint32 {
	ox, oy, width, height := pic.origin()

	if x < 0 || x >= width || y < 0 || y >= height {
		switch pic.repeat {
		case proto.RenderRepeatNormal:
			x, y = mod(x, width), mod(y, height)
		case proto.RenderRepeatPad:
			x, y = min(max(x, 0), width-1), min(max(y, 0), height-1)
		case proto.RenderRepeatReflect:
			if x = mod(x, 2*width); x >= width {
				x = 2*width - 1 - x
			}

			if y = mod(y, 2*height); y >= height {
				y = 2*height - 1 - y
			}
		default:
			return 0
		}
	}

	x, y = x+ox, y+oy
	if x < 0 || x >= pic.cv.width || y < 0 || y >= pic.cv.height {
		return 0
	}

	return toARGB(pic.depth, pic.cv.pix[y*pic.cv.width+x])
}

func (pic *picture) sample(u, v float64) uint32 {
	if !pic.bilinear {
		return pic.pixel(int(math.Floor(u)), int(math.Floor(v)))
	}

	u, v = u-0.5, v-0.5
	x, y := int(math.Floor(u)), int(math.Floor(v))
	fx, fy := uint32((u-float64(x))*256), uint32((v-float64(y))*256)
	p00, p10, p01, p11 := pic.pixel(x, y), pic.pixel(x+1, y), pic.pixel(x, y+1), pic.pixel(x+1, y+1)

	var out uint32

	for shift := 0; shift < 32; shift += 8 {
		top := (p00>>shift&0xff)*(256-fx) + (p10>>shift&0xff)*fx
		bottom := (p01>>shift&0xff)*(256-fx) + (p11>>shift&0xff)*fx
		out |= (top*(256-fy) + bottom*fy + 1<<15) >> 16 << shift
	}

	return out
}

func (pic *picture) fetch(buf []uint32, x, y int) {
	switch {
	case pic.cv == nil && pic.shade == nil:
		for i := range buf {
			buf[i] = pic.color
		}
	case pic.cv != nil && pic.matrix == nil && pic.repeat == proto.RenderRepeatNone:
		clear(buf)

		ox, oy, width, height := pic.origin()
		if y < 0 || y >= height || oy+y < 0 || oy+y >= pic.cv.height {
			return
		}

		x0, x1 := max(x, 0, -ox), min(x+len(buf), width, pic.cv.width-ox)
		if x0 >= x1 {
			return
		}

		row := pic.cv.pix[(oy+y)*pic.cv.width+ox+x0:][:x1-x0]
		out := buf[x0-x:]

		if pic.depth == 32 {
			copy(out, row)
			return
		}

		for i, v := range row {
			out[i] = toARGB(pic.depth, v)
		}
	case pic.cv != nil && pic.matrix == nil:
		for i := range buf {
			buf[i] = pic.pixel(x+i, y)
		}
	default:
		for i := range buf {
			u, v := float64(x+i)+0.5, float64(y)+0.5

			if m := pic.matrix; m != nil {
				w := m[6]*u + m[7]*v + m[8]
				if w == 0 {
					buf[i] = 0
					continue
				}

				u, v = (m[0]*u+m[1]*v+m[2])/w, (m[3]*u+m[4]*v+m[5])/w
			}

			if pic.shade != nil {
				buf[i] = pic.shade(u, v)
			} else {
				buf[i] = pic.sample(u, v)
			}
		}
	}
}

func (pic *picture) target() (region, int, int) {
	var clip region

	ox, oy := 0, 0

	if w := pic.win; w != nil {
		ox, oy = w.ox, w.oy
		clip = w.vis

		if pic.subwindows == proto.SubwindowModeIncludeInferiors {
			clip = w.inner
		}
	} else {
		clip = rectRegion(pic.cv.bounds())
	}

	if pic.clip != nil {
		clip = clip.intersect(pic.clip.translate(ox+pic.clipX, oy+pic.clipY))
	}

	return clip, ox, oy
}

func (s *Server) composite(op uint8, src, mask, dst *picture, sx, sy, mx, my, dx, dy, width, height int) error {
	if !validOp(op) {
		return bad(proto.RenderBadPictOp, uint32(op))
	}

	if dst.cv == nil {
		return bad(proto.BadMatch, 0)
	}

	clip, ox, oy := dst.target()
	clip = clip.intersect(rectRegion(rect{ox + dx, oy + dy, ox + dx + width, oy + dy + height}))

	for _, from := range []struct {
		pic  *picture
		x, y int
	}{{src, sx, sy}, {mask, mx, my}} {
		if p := from.pic; p != nil && p.cv != nil && p.clip != nil {
			clip = clip.intersect(p.clip.translate(p.clipX+ox+dx-from.x, p.clipY+oy+dy-from.y))
		}
	}

	b := clip.bounds()
	if b.empty() {
		return nil
	}

	if !s.spend(b) {
		return bad(proto.BadAlloc, 0)
	}

	s.touched(dst.cv, b)

	sx, sy, mx, my = sx-ox-dx, sy-oy-dy, mx-ox-dx, my-oy-dy
	cols := b.x1 - b.x0
	component := mask != nil && mask.component && (mask.cv == nil || mask.depth >= 24)

	var stored, storedMask []uint32

	if src.cv == dst.cv {
		stored = make([]uint32, cols*(b.y1-b.y0))
		for y := b.y0; y < b.y1; y++ {
			src.fetch(stored[(y-b.y0)*cols:][:cols], b.x0+sx, y+sy)
		}
	}

	if mask != nil && mask.cv == dst.cv {
		storedMask = make([]uint32, cols*(b.y1-b.y0))
		for y := b.y0; y < b.y1; y++ {
			mask.fetch(storedMask[(y-b.y0)*cols:][:cols], b.x0+mx, y+my)
		}
	}

	line, maskLine := make([]uint32, cols), make([]uint32, cols)

	for _, bd := range clip.bands {
		for y := bd.y0; y < bd.y1; y++ {
			for k := 0; k+1 < len(bd.walls); k += 2 {
				x0, x1 := bd.walls[k], bd.walls[k+1]
				from := line[:x1-x0]

				if stored != nil {
					from = stored[(y-b.y0)*cols+x0-b.x0:][:x1-x0]
				} else {
					src.fetch(from, x0+sx, y+sy)
				}

				var cover []uint32

				switch {
				case storedMask != nil:
					cover = storedMask[(y-b.y0)*cols+x0-b.x0:][:x1-x0]
				case mask != nil:
					cover = maskLine[:x1-x0]
					mask.fetch(cover, x0+mx, y+my)
				}

				merge(op, dst.depth, dst.cv.pix[y*dst.cv.width+x0:y*dst.cv.width+x1], from, cover, component)
			}
		}
	}

	return nil
}
