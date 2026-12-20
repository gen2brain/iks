package iks

import (
	"math"

	"github.com/gen2brain/iks/internal/proto"
)

const subRows = 16

type coverage struct {
	area  rect
	width int
	a     []float32
}

type outline interface {
	extents() (x0, y0, x1, y1 float64)
	vertical() bool
	span(y float64) (float64, float64, bool)
}

type trapezoid struct {
	top, bottom    float64
	lx, ly, ldx    float64
	rx, ry, rdx    float64
	left, right    [2]float64
	xmin, xmax     float64
	straight, good bool
}

func newTrapezoid(top, bottom proto.RenderFixed, left, right proto.RenderLinefix) trapezoid {
	t := trapezoid{top: fixed(top), bottom: fixed(bottom)}
	if left.P1.Y == left.P2.Y || right.P1.Y == right.P2.Y || bottom <= top {
		return t
	}

	t.good = true
	t.lx, t.ly = fixed(left.P1.X), fixed(left.P1.Y)
	t.ldx = (fixed(left.P2.X) - t.lx) / (fixed(left.P2.Y) - t.ly)
	t.rx, t.ry = fixed(right.P1.X), fixed(right.P1.Y)
	t.rdx = (fixed(right.P2.X) - t.rx) / (fixed(right.P2.Y) - t.ry)
	t.straight = t.ldx == 0 && t.rdx == 0

	l0, r0, _ := t.span(t.top)
	l1, r1, _ := t.span(t.bottom)
	t.xmin, t.xmax = min(l0, l1), max(r0, r1)

	return t
}

func (t trapezoid) extents() (float64, float64, float64, float64) {
	return t.xmin, t.top, t.xmax, t.bottom
}

func (t trapezoid) vertical() bool { return t.straight }

func (t trapezoid) span(y float64) (float64, float64, bool) {
	return t.lx + (y-t.ly)*t.ldx, t.rx + (y-t.ry)*t.rdx, t.good
}

type triangle [3]fpoint

func newTriangle(a, b, c proto.RenderPointfix) triangle {
	return triangle{{fixed(a.X), fixed(a.Y)}, {fixed(b.X), fixed(b.Y)}, {fixed(c.X), fixed(c.Y)}}
}

func (t triangle) extents() (float64, float64, float64, float64) {
	return min(t[0].x, t[1].x, t[2].x), min(t[0].y, t[1].y, t[2].y), max(t[0].x, t[1].x, t[2].x), max(t[0].y, t[1].y, t[2].y)
}

func (t triangle) vertical() bool { return false }

func (t triangle) span(y float64) (float64, float64, bool) {
	left, right := math.Inf(1), math.Inf(-1)

	for i := range t {
		a, b := t[i], t[(i+1)%3]
		if a.y > b.y {
			a, b = b, a
		}

		if y < a.y || y >= b.y {
			continue
		}

		x := a.x + (y-a.y)*(b.x-a.x)/(b.y-a.y)
		left, right = min(left, x), max(right, x)
	}

	return left, right, left < right
}

func (cv *coverage) add(y int, left, right float64, weight float32) {
	left, right = max(left, float64(cv.area.x0)), min(right, float64(cv.area.x1))
	if left >= right {
		return
	}

	row := cv.a[(y-cv.area.y0)*(cv.width+1):]
	first, last := int(math.Floor(left)), int(math.Ceil(right))-1

	if first == last {
		part := float32(right-left) * weight
		row[first-cv.area.x0] += part
		row[first-cv.area.x0+1] -= part

		return
	}

	head, tail := float32(float64(first+1)-left)*weight, float32(right-float64(last))*weight
	row[first-cv.area.x0] += head
	row[first-cv.area.x0+1] += weight - head
	row[last-cv.area.x0] += tail - weight
	row[last-cv.area.x0+1] -= tail
}

func (cv *coverage) fill(o outline) {
	_, top, _, bottom := o.extents()

	for y := max(cv.area.y0, int(math.Floor(top))); y < cv.area.y1 && float64(y) < bottom; y++ {
		if o.vertical() {
			if weight := min(bottom, float64(y+1)) - max(top, float64(y)); weight > 0 {
				left, right, _ := o.span(top)
				cv.add(y, left, right, float32(weight))
			}

			continue
		}

		for k := range subRows {
			at := float64(y) + (float64(k)+0.5)/subRows
			if at < top || at >= bottom {
				continue
			}

			if left, right, ok := o.span(at); ok {
				cv.add(y, left, right, 1.0/subRows)
			}
		}
	}
}

func (s *Server) cover(op uint8, src, dst *picture, depth uint8, sx, sy int, ref fpoint, shapes []outline) error {
	if dst.cv == nil {
		return bad(proto.BadMatch, 0)
	}

	if len(shapes) == 0 {
		return nil
	}

	x0, y0, x1, y1 := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)

	for _, o := range shapes {
		ax, ay, bx, by := o.extents()
		if ax < bx && ay < by {
			x0, y0, x1, y1 = min(x0, ax), min(y0, ay), max(x1, bx), max(y1, by)
		}
	}

	clip, ox, oy := dst.target()
	limit := clip.bounds()
	limit = rect{limit.x0 - ox, limit.y0 - oy, limit.x1 - ox, limit.y1 - oy}

	if x0 >= x1 || y0 >= y1 || limit.empty() {
		return nil
	}

	area := rect{
		clampInt(math.Floor(x0), limit.x0, limit.x1), clampInt(math.Floor(y0), limit.y0, limit.y1),
		clampInt(math.Ceil(x1), limit.x0, limit.x1), clampInt(math.Ceil(y1), limit.y0, limit.y1),
	}
	if area.empty() {
		return nil
	}

	cv := &coverage{area: area, width: area.x1 - area.x0}
	cv.a = s.weights((cv.width + 1) * (area.y1 - area.y0))

	for _, o := range shapes {
		cv.fill(o)
	}

	mask := canvas{width: cv.width, height: area.y1 - area.y0, depth: depth, pix: s.scratch(cv.width * (area.y1 - area.y0))}
	top := float32(255)

	switch depth {
	case 1:
		top = 1
	case 4:
		top = 15
	}

	for y := range area.y1 - area.y0 {
		var a float32

		out := mask.pix[y*cv.width : (y+1)*cv.width]
		for x, step := range cv.a[y*(cv.width+1) : y*(cv.width+1)+cv.width] {
			a += step
			out[x] = uint32(min(max(a, 0), 1)*top + 0.5)
		}
	}

	return s.composite(op, src, &picture{cv: &mask, depth: depth}, dst,
		sx+area.x0-int(math.Floor(ref.x)), sy+area.y0-int(math.Floor(ref.y)), 0, 0, area.x0, area.y0, cv.width, area.y1-area.y0)
}

func (c *client) shapes(op uint8, srcID, dstID proto.RenderPicture, format proto.RenderPictformat, sx, sy int16, ref fpoint, shapes []outline) error {
	s := c.s

	src, err := s.picture(srcID)
	if err != nil {
		return err
	}

	dst, err := s.picture(dstID)
	if err != nil {
		return err
	}

	if !validOp(op) {
		return bad(proto.RenderBadPictOp, uint32(op))
	}

	if format != 0 {
		depth, err := formatDepth(format)
		if err != nil {
			return err
		}

		if depth >= 24 {
			return bad(proto.BadMatch, 0)
		}

		return s.cover(op, src, dst, depth, int(sx), int(sy), ref, shapes)
	}

	depth := uint8(8)
	if dst.sharp {
		depth = 1
	}

	for i := range shapes {
		if err := s.cover(op, src, dst, depth, int(sx), int(sy), ref, shapes[i:i+1]); err != nil {
			return err
		}
	}

	return nil
}

func (c *client) RenderTrapezoids(q *proto.RenderTrapezoidsRequest) error {
	var (
		shapes []outline
		ref    fpoint
	)

	for i, t := range q.Traps {
		if i == 0 {
			ref = fpoint{fixed(t.Left.P1.X), fixed(t.Left.P1.Y)}
		}

		shapes = append(shapes, newTrapezoid(t.Top, t.Bottom, t.Left, t.Right))
	}

	return c.shapes(q.Op, q.Src, q.Dst, q.MaskFormat, q.SrcX, q.SrcY, ref, shapes)
}

func (c *client) triangles(op uint8, src, dst proto.RenderPicture, format proto.RenderPictformat, sx, sy int16, tris []triangle) error {
	var (
		shapes []outline
		ref    fpoint
	)

	for i, t := range tris {
		if i == 0 {
			ref = t[0]
		}

		shapes = append(shapes, t)
	}

	return c.shapes(op, src, dst, format, sx, sy, ref, shapes)
}

func (c *client) RenderTriangles(q *proto.RenderTrianglesRequest) error {
	var tris []triangle

	for _, t := range q.Triangles {
		tris = append(tris, newTriangle(t.P1, t.P2, t.P3))
	}

	return c.triangles(q.Op, q.Src, q.Dst, q.MaskFormat, q.SrcX, q.SrcY, tris)
}

func (c *client) RenderTriStrip(q *proto.RenderTriStripRequest) error {
	var tris []triangle

	for i := 2; i < len(q.Points); i++ {
		tris = append(tris, newTriangle(q.Points[i-2], q.Points[i-1], q.Points[i]))
	}

	return c.triangles(q.Op, q.Src, q.Dst, q.MaskFormat, q.SrcX, q.SrcY, tris)
}

func (c *client) RenderTriFan(q *proto.RenderTriFanRequest) error {
	var tris []triangle

	for i := 2; i < len(q.Points); i++ {
		tris = append(tris, newTriangle(q.Points[0], q.Points[i-1], q.Points[i]))
	}

	return c.triangles(q.Op, q.Src, q.Dst, q.MaskFormat, q.SrcX, q.SrcY, tris)
}

func (c *client) RenderAddTraps(q *proto.RenderAddTrapsRequest) error {
	s := c.s

	dst, err := s.picture(q.Picture)
	if err != nil {
		return err
	}

	var shapes []outline

	move := func(p proto.RenderPointfix) proto.RenderPointfix {
		return proto.RenderPointfix{X: p.X + proto.RenderFixed(q.XOff)<<16, Y: p.Y + proto.RenderFixed(q.YOff)<<16}
	}

	for _, t := range q.Traps {
		left := proto.RenderLinefix{P1: move(proto.RenderPointfix{X: t.Top.L, Y: t.Top.Y}), P2: move(proto.RenderPointfix{X: t.Bot.L, Y: t.Bot.Y})}
		right := proto.RenderLinefix{P1: move(proto.RenderPointfix{X: t.Top.R, Y: t.Top.Y}), P2: move(proto.RenderPointfix{X: t.Bot.R, Y: t.Bot.Y})}
		shapes = append(shapes, newTrapezoid(left.P1.Y, left.P2.Y, left, right))
	}

	return s.cover(proto.RenderPictOpAdd, &picture{color: 0xffffffff}, dst, 8, 0, 0, fpoint{}, shapes)
}
