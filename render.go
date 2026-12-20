package iks

import (
	"github.com/gen2brain/iks/internal/proto"
)

type canvas struct {
	width  int
	height int
	depth  uint8
	pix    []uint32
	dirt   rect
}

func newCanvas(width, height int, depth uint8) canvas {
	return canvas{width: width, height: height, depth: depth, pix: make([]uint32, width*height)}
}

func (cv *canvas) bounds() rect { return rect{0, 0, cv.width, cv.height} }

func depthMask(depth uint8) uint32 {
	switch depth {
	case 1:
		return 1
	case 4:
		return 0xf
	case 8:
		return 0xff
	case 32:
		return 0xffffffff
	}

	return 0xffffff
}

type pixmap struct {
	canvas
	id   proto.Pixmap
	refs int
}

func rop(function uint8, src, dst uint32) uint32 {
	switch function {
	case proto.GXClear:
		return 0
	case proto.GXAnd:
		return src & dst
	case proto.GXAndReverse:
		return src &^ dst
	case proto.GXCopy:
		return src
	case proto.GXAndInverted:
		return ^src & dst
	case proto.GXNoop:
		return dst
	case proto.GXXor:
		return src ^ dst
	case proto.GXOr:
		return src | dst
	case proto.GXNor:
		return ^(src | dst)
	case proto.GXEquiv:
		return ^src ^ dst
	case proto.GXInvert:
		return ^dst
	case proto.GXOrReverse:
		return src | ^dst
	case proto.GXCopyInverted:
		return ^src
	case proto.GXOrInverted:
		return ^src | dst
	case proto.GXNand:
		return ^(src & dst)
	}

	return ^uint32(0)
}

type painter struct {
	dst      *canvas
	clip     region
	ox, oy   int
	function uint8
	planes   uint32
	depth    uint8
	style    uint8
	fg, bg   uint32
	tile     *pixmap
	stipple  *pixmap
	tx, ty   int
	win      *window
	s        *Server
	base     region
	limit    rect
	bounded  bool
	hint     int
	meter    *Server
}

func (p *painter) bounds() rect {
	if !p.bounded {
		p.limit, p.bounded = p.clip.bounds(), true
	}

	return p.limit
}

func (p *painter) local() rect {
	b := p.bounds()
	return rect{b.x0 - p.ox, b.y0 - p.oy, b.x1 - p.ox, b.y1 - p.oy}
}

func (p *painter) touch(r rect) bool {
	r = r.intersect(p.bounds())

	if p.meter != nil && !p.meter.spend(r) {
		return false
	}

	if p.s != nil {
		p.s.touched(p.dst, r)
	}

	return true
}

func mod(a, n int) int {
	a %= n
	if a < 0 {
		a += n
	}

	return a
}

func fill32(row []uint32, v uint32) {
	if len(row) < 32 {
		for i := range row {
			row[i] = v
		}

		return
	}

	row[0] = v

	for n := 1; n < len(row); n *= 2 {
		copy(row[n:], row[:n])
	}
}

func (p *painter) walls(y int) []int {
	bands := p.clip.bands

	if p.hint < len(bands) && bands[p.hint].y0 <= y && y < bands[p.hint].y1 {
		return bands[p.hint].walls
	}

	i, found := p.clip.find(y)
	if !found {
		return nil
	}

	p.hint = i

	return bands[i].walls
}

func (p *painter) run(x0, x1, y int) {
	row := p.dst.pix[y*p.dst.width+x0 : y*p.dst.width+x1]
	style := p.style

	if style == proto.FillStyleTiled && p.tile == nil || style != proto.FillStyleTiled && style != proto.FillStyleSolid && p.stipple == nil {
		style = proto.FillStyleSolid
	}

	switch style {
	case proto.FillStyleSolid:
		if p.function == proto.GXCopy && p.planes == depthMask(p.depth) {
			fill32(row, p.fg&p.planes)

			return
		}

		for i, d := range row {
			row[i] = d&^p.planes | rop(p.function, p.fg, d)&p.planes
		}
	case proto.FillStyleTiled:
		t := p.tile
		line := t.pix[mod(y-p.ty, t.height)*t.width:]
		sx := mod(x0-p.tx, t.width)

		for i, d := range row {
			row[i] = d&^p.planes | rop(p.function, line[sx], d)&p.planes

			if sx++; sx == t.width {
				sx = 0
			}
		}
	default:
		t := p.stipple
		line := t.pix[mod(y-p.ty, t.height)*t.width:]
		sx := mod(x0-p.tx, t.width)

		for i, d := range row {
			switch {
			case line[sx]&1 != 0:
				row[i] = d&^p.planes | rop(p.function, p.fg, d)&p.planes
			case style == proto.FillStyleOpaqueStippled:
				row[i] = d&^p.planes | rop(p.function, p.bg, d)&p.planes
			}

			if sx++; sx == t.width {
				sx = 0
			}
		}
	}
}

func (p *painter) fill(r rect) {
	r = rect{r.x0 + p.ox, r.y0 + p.oy, r.x1 + p.ox, r.y1 + p.oy}
	if !p.touch(r) {
		return
	}

	for _, bd := range p.clip.bands {
		if bd.y1 <= r.y0 {
			continue
		}

		if bd.y0 >= r.y1 {
			break
		}

		for k := 0; k+1 < len(bd.walls); k += 2 {
			x0, x1 := max(bd.walls[k], r.x0), min(bd.walls[k+1], r.x1)
			if x0 >= x1 {
				continue
			}

			for y := max(bd.y0, r.y0); y < min(bd.y1, r.y1); y++ {
				p.run(x0, x1, y)
			}
		}
	}
}

func (p *painter) span(x0, x1, y int) {
	x0, x1, y = x0+p.ox, x1+p.ox, y+p.oy
	if !p.touch(rect{x0, y, x1, y + 1}) {
		return
	}
	walls := p.walls(y)

	for k := 0; k+1 < len(walls); k += 2 {
		if a, b := max(walls[k], x0), min(walls[k+1], x1); a < b {
			p.run(a, b, y)
		}
	}
}

func (p *painter) point(x, y int) {
	p.span(x, x+1, y)
}

func (p *painter) dots(r rect, count int) bool {
	if p.meter != nil && !p.meter.spend(rect{0, 0, count, 1}) {
		return false
	}

	if p.s != nil {
		p.s.touched(p.dst, rect{r.x0 + p.ox, r.y0 + p.oy, r.x1 + p.ox, r.y1 + p.oy}.intersect(p.bounds()))
	}

	return true
}

func (p *painter) dot(x, y int) {
	x, y = x+p.ox, y+p.oy
	walls := p.walls(y)

	for k := 0; k+1 < len(walls); k += 2 {
		if walls[k] <= x && x < walls[k+1] {
			p.run(x, x+1, y)
			return
		}
	}
}

func (p *painter) blit(src []uint32, stride int, dx, dy, width, height int) {
	dx, dy = dx+p.ox, dy+p.oy
	if !p.touch(rect{dx, dy, dx + width, dy + height}) {
		return
	}
	plain := p.function == proto.GXCopy && p.planes == depthMask(p.depth)

	for _, bd := range p.clip.bands {
		if bd.y1 <= dy {
			continue
		}

		if bd.y0 >= dy+height {
			break
		}

		for k := 0; k+1 < len(bd.walls); k += 2 {
			x0, x1 := max(bd.walls[k], dx), min(bd.walls[k+1], dx+width)
			if x0 >= x1 {
				continue
			}

			for y := max(bd.y0, dy); y < min(bd.y1, dy+height); y++ {
				from := src[(y-dy)*stride+x0-dx : (y-dy)*stride+x1-dx]
				to := p.dst.pix[y*p.dst.width+x0 : y*p.dst.width+x1]

				if plain {
					copy(to, from)
					continue
				}

				for i, d := range to {
					to[i] = d&^p.planes | rop(p.function, from[i], d)&p.planes
				}
			}
		}
	}
}

func (p *painter) solid() *painter {
	q := *p
	q.style = proto.FillStyleSolid

	return &q
}
