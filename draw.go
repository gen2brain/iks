package iks

import (
	"cmp"
	"math"
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

type fpoint struct {
	x, y float64
}

type edge struct {
	y0, y1   float64
	x, slope float64
	dir      int
}

func clampInt(v float64, low, high int) int {
	switch {
	case v <= float64(low):
		return low
	case v >= float64(high):
		return high
	}

	return int(v)
}

func polyRegion(points []fpoint, winding bool, limit rect) region {
	var out region

	if len(points) < 3 || limit.empty() {
		return out
	}

	edges := make([]edge, 0, len(points))
	bottom := math.Inf(-1)

	for i, a := range points {
		b := points[(i+1)%len(points)]
		dir := 1

		if a.y > b.y {
			a, b, dir = b, a, -1
		}

		if a.y == b.y {
			continue
		}

		edges = append(edges, edge{a.y, b.y, a.x, (b.x - a.x) / (b.y - a.y), dir})
		bottom = max(bottom, b.y)
	}

	if len(edges) == 0 {
		return out
	}

	slices.SortFunc(edges, func(a, b edge) int {
		switch {
		case a.y0 < b.y0:
			return -1
		case a.y0 > b.y0:
			return 1
		}

		return 0
	})

	type crossing struct {
		x   float64
		dir int
	}

	var (
		crossings []crossing
		active    []int
	)

	next := 0
	first := clampInt(math.Floor(edges[0].y0), limit.y0, limit.y1)
	last := clampInt(math.Ceil(bottom), limit.y0-1, limit.y1-1)

	for y := first; y <= last; y++ {
		center := float64(y) + 0.5

		for next < len(edges) && edges[next].y0 <= center {
			active = append(active, next)
			next++
		}

		active = slices.DeleteFunc(active, func(i int) bool { return edges[i].y1 <= center })
		crossings = crossings[:0]

		for _, i := range active {
			e := &edges[i]
			crossings = append(crossings, crossing{e.x + (center-e.y0)*e.slope, e.dir})
		}

		slices.SortFunc(crossings, func(a, b crossing) int {
			switch {
			case a.x < b.x:
				return -1
			case a.x > b.x:
				return 1
			}

			return 0
		})

		var walls []int

		count, start := 0, 0

		for _, cr := range crossings {
			before := count

			if winding {
				count += cr.dir
			} else {
				count ^= 1
			}

			x := clampInt(math.Ceil(cr.x-0.5), limit.x0, limit.x1)

			switch {
			case before == 0 && count != 0:
				start = x
			case before != 0 && count == 0 && x > start:
				if n := len(walls); n > 0 && walls[n-1] >= start {
					walls[n-1] = max(walls[n-1], x)
				} else {
					walls = append(walls, start, x)
				}
			}
		}

		out.addRow(y, walls)
	}

	return out
}

func discRegion(cx, cy, diameter float64, limit rect) region {
	var out region

	if limit.empty() {
		return out
	}

	radius := diameter / 2
	first := clampInt(math.Floor(cy-radius), limit.y0, limit.y1)
	last := clampInt(math.Ceil(cy+radius), limit.y0-1, limit.y1-1)

	for y := first; y <= last; y++ {
		dy := float64(y) + 0.5 - cy
		if dy*dy > radius*radius {
			continue
		}

		half := math.Sqrt(radius*radius - dy*dy)
		x0 := clampInt(math.Ceil(cx-half-0.5), limit.x0, limit.x1)
		x1 := clampInt(math.Ceil(cx+half-0.5), limit.x0, limit.x1)

		if x0 < x1 {
			out.addRow(y, []int{x0, x1})
		}
	}

	return out
}

func (p *painter) region(r region) {
	for _, rc := range r.rects() {
		p.fill(rc)
	}
}

func (p *painter) thin(x0, y0, x1, y1 int, last bool, ink func(int64) *painter) {
	dx, dy := int64(x1-x0), int64(y1-y0)
	sx, sy := 1, 1

	if dx < 0 {
		dx, sx = -dx, -1
	}

	if dy < 0 {
		dy, sy = -dy, -1
	}

	steep := dy > dx
	if steep {
		x0, y0, dx, dy, sx, sy = y0, x0, dy, dx, sy, sx
	}

	b := p.local()
	low, high := b.x0, b.x1-1

	if steep {
		low, high = b.y0, b.y1-1
	}

	from, to := int64(low-x0), int64(high-x0)
	if sx < 0 {
		from, to = int64(x0-high), int64(x0-low)
	}

	end := dx - 1
	if last {
		end = dx
	}

	from, to = max(from, 0), min(to, end)

	round := dx
	if sy < 0 {
		round = dx - 1
	}

	if from > to {
		return
	}

	at := func(i int64) (int, int) {
		major, minor := x0+sx*int(i), y0

		if dx > 0 {
			minor += sy * int((2*dy*i+round)/(2*dx))
		}

		if steep {
			return minor, major
		}

		return major, minor
	}

	ax, ay := at(from)
	bx, by := at(to)

	if !p.dots(rect{min(ax, bx), min(ay, by), max(ax, bx) + 1, max(ay, by) + 1}, int(to-from+1)) {
		return
	}

	for i := from; i <= to; i++ {
		on := p
		if ink != nil {
			if on = ink(i); on == nil {
				continue
			}
		}

		on.dot(at(i))
	}
}

func (p *painter) dashed(g *gc, points []fpoint, closed bool) {
	total := int64(0)
	for _, d := range g.dashes {
		total += int64(d)
	}

	solid := *g
	solid.lineStyle = proto.LineStyleSolid

	if total == 0 || len(points) < 2 {
		p.stroke(&solid, points, closed)
		return
	}

	if closed && points[0] != points[len(points)-1] {
		points = append(slices.Clone(points), points[0])
	}

	var odd *painter

	if g.lineStyle == proto.LineStyleDoubleDash {
		other := *p
		if other.style == proto.FillStyleSolid || other.style == proto.FillStyleStippled {
			other.fg = p.bg
		}

		odd = &other
	}

	pick := func(index int) *painter {
		if index%2 == 0 {
			return p
		}

		return odd
	}

	at := func(pos int64) (int, int64) {
		pos = (pos + int64(g.dashOffset)) % total

		for i, d := range g.dashes {
			if pos < int64(d) {
				return i, int64(d) - pos
			}

			pos -= int64(d)
		}

		return 0, 0
	}

	if g.lineWidth <= 1 {
		var pos int64

		for i := range len(points) - 1 {
			a, b := points[i], points[i+1]
			x0, y0, x1, y1 := int(a.x), int(a.y), int(b.x), int(b.y)
			start := pos
			last := !closed && i == len(points)-2 && g.capStyle != proto.CapStyleNotLast

			p.thin(x0, y0, x1, y1, last, func(k int64) *painter {
				index, _ := at(start + k)
				return pick(index)
			})

			pos += int64(max(max(x1-x0, x0-x1), max(y1-y0, y0-y1)))
		}

		return
	}

	if solid.capStyle == proto.CapStyleNotLast {
		solid.capStyle = proto.CapStyleButt
	}

	gap := solid
	gap.capStyle = proto.CapStyleButt

	reach := float64(g.lineWidth)
	limit := p.local()
	index, whole := at(0)
	left := float64(whole)
	run := []fpoint{points[0]}

	emit := func() {
		to := pick(index)
		if to == nil || len(run) < 2 {
			return
		}

		x0, y0, x1, y1 := run[0].x, run[0].y, run[0].x, run[0].y
		for _, pt := range run[1:] {
			x0, y0, x1, y1 = min(x0, pt.x), min(y0, pt.y), max(x1, pt.x), max(y1, pt.y)
		}

		if x1+reach < float64(limit.x0) || x0-reach > float64(limit.x1) || y1+reach < float64(limit.y0) || y0-reach > float64(limit.y1) {
			return
		}

		if index%2 == 0 {
			to.stroke(&solid, run, false)
		} else {
			to.stroke(&gap, run, false)
		}
	}

	for i := range len(points) - 1 {
		a, b := points[i], points[i+1]

		length := math.Hypot(b.x-a.x, b.y-a.y)
		if length == 0 {
			continue
		}

		dx, dy := (b.x-a.x)/length, (b.y-a.y)/length
		done := 0.0

		for length-done > left {
			done += left
			pt := fpoint{a.x + dx*done, a.y + dy*done}
			run = append(run, pt)
			emit()

			run = []fpoint{pt}
			index = (index + 1) % len(g.dashes)
			left = float64(g.dashes[index])
		}

		left -= length - done
		run = append(run, b)
	}

	emit()
}

func (p *painter) stroke(g *gc, points []fpoint, closed bool) {
	if len(points) == 0 {
		return
	}

	if g.lineStyle != proto.LineStyleSolid {
		p.dashed(g, points, closed)
		return
	}

	if closed && len(points) > 1 && points[0] == points[len(points)-1] {
		points = points[:len(points)-1]
	}

	if len(points) == 1 {
		closed = false
	}

	segments := len(points) - 1
	if closed {
		segments = len(points)
	}

	if g.lineWidth <= 1 {
		if segments == 0 {
			if g.capStyle != proto.CapStyleNotLast {
				p.point(int(points[0].x), int(points[0].y))
			}

			return
		}

		for i := range segments {
			a, b := points[i], points[(i+1)%len(points)]
			last := !closed && i == segments-1 && g.capStyle != proto.CapStyleNotLast
			p.thin(int(a.x), int(a.y), int(b.x), int(b.y), last, nil)
		}

		return
	}

	width := float64(g.lineWidth)
	half := width / 2
	limit := p.local()

	var parts []region

	type side struct {
		a, b   fpoint
		dx, dy float64
		ok     bool
	}

	sides := make([]side, segments)

	for i := range segments {
		a, b := points[i], points[(i+1)%len(points)]

		length := math.Hypot(b.x-a.x, b.y-a.y)
		if length == 0 {
			continue
		}

		sd := side{a: a, b: b, dx: (b.x - a.x) / length, dy: (b.y - a.y) / length, ok: true}
		sides[i] = sd

		if !closed && g.capStyle == proto.CapStyleProjecting {
			if i == 0 {
				a = fpoint{a.x - sd.dx*half, a.y - sd.dy*half}
			}

			if i == segments-1 {
				b = fpoint{b.x + sd.dx*half, b.y + sd.dy*half}
			}
		}

		nx, ny := -sd.dy*half, sd.dx*half

		parts = append(parts, polyRegion([]fpoint{{a.x + nx, a.y + ny}, {b.x + nx, b.y + ny}, {b.x - nx, b.y - ny}, {a.x - nx, a.y - ny}}, true, limit))
	}

	join := func(s1, s2 side) {
		if !s1.ok || !s2.ok {
			return
		}

		v := s1.b

		if g.joinStyle == proto.JoinStyleRound {
			parts = append(parts, discRegion(v.x, v.y, width, limit))
			return
		}

		cross := s1.dx*s2.dy - s1.dy*s2.dx
		if cross == 0 {
			return
		}

		sign := 1.0
		if cross > 0 {
			sign = -1
		}

		n1 := fpoint{-s1.dy * half * sign, s1.dx * half * sign}
		n2 := fpoint{-s2.dy * half * sign, s2.dx * half * sign}
		poly := []fpoint{v, {v.x + n1.x, v.y + n1.y}, {v.x + n2.x, v.y + n2.y}}

		dot := s1.dx*s2.dx + s1.dy*s2.dy
		if g.joinStyle == proto.JoinStyleMiter && -dot < math.Cos(11*math.Pi/180) {
			k := 1 / (1 + dot)
			tip := fpoint{v.x + (n1.x+n2.x)*k, v.y + (n1.y+n2.y)*k}
			poly = []fpoint{v, {v.x + n1.x, v.y + n1.y}, tip, {v.x + n2.x, v.y + n2.y}}
		}

		parts = append(parts, polyRegion(poly, true, limit))
	}

	for i := 1; i < segments; i++ {
		join(sides[i-1], sides[i])
	}

	if closed && segments > 1 {
		join(sides[segments-1], sides[0])
	}

	if !closed && g.capStyle == proto.CapStyleRound {
		parts = append(parts, discRegion(points[0].x, points[0].y, width, limit))
		parts = append(parts, discRegion(points[len(points)-1].x, points[len(points)-1].y, width, limit))
	}

	p.region(unionRegions(parts))
}

func path(points []proto.Point, mode uint8) ([]fpoint, error) {
	if mode > proto.CoordModePrevious {
		return nil, bad(proto.BadValue, uint32(mode))
	}

	out := make([]fpoint, len(points))
	x, y := 0, 0

	for i, pt := range points {
		if mode == proto.CoordModePrevious {
			x, y = int(int16(x+int(pt.X))), int(int16(y+int(pt.Y)))
		} else {
			x, y = int(pt.X), int(pt.Y)
		}

		out[i] = fpoint{float64(x), float64(y)}
	}

	return out, nil
}

func (c *client) PolyPoint(q *proto.PolyPointRequest) error {
	p, _, err := c.s.painter(q.Drawable, q.Gc)
	if err != nil {
		return err
	}

	points, err := path(q.Points, q.CoordinateMode)
	if err != nil {
		return err
	}

	p = p.solid()

	for _, pt := range points {
		p.point(int(pt.x), int(pt.y))
	}

	return nil
}

func (c *client) PolyLine(q *proto.PolyLineRequest) error {
	p, g, err := c.s.painter(q.Drawable, q.Gc)
	if err != nil {
		return err
	}

	points, err := path(q.Points, q.CoordinateMode)
	if err != nil {
		return err
	}

	p.stroke(g, points, len(points) > 2 && points[0] == points[len(points)-1])

	return nil
}

func (c *client) PolySegment(q *proto.PolySegmentRequest) error {
	p, g, err := c.s.painter(q.Drawable, q.Gc)
	if err != nil {
		return err
	}

	for _, sg := range q.Segments {
		p.stroke(g, []fpoint{{float64(sg.X1), float64(sg.Y1)}, {float64(sg.X2), float64(sg.Y2)}}, false)
	}

	return nil
}

func (c *client) PolyRectangle(q *proto.PolyRectangleRequest) error {
	p, g, err := c.s.painter(q.Drawable, q.Gc)
	if err != nil {
		return err
	}

	for _, rc := range q.Rectangles {
		if rc.Width == 0 && rc.Height == 0 && g.lineWidth <= 1 {
			p.point(int(rc.X), int(rc.Y))
			continue
		}

		x0, y0 := float64(rc.X), float64(rc.Y)
		x1, y1 := x0+float64(rc.Width), y0+float64(rc.Height)
		p.stroke(g, []fpoint{{x0, y0}, {x1, y0}, {x1, y1}, {x0, y1}}, true)
	}

	return nil
}

func (c *client) PolyFillRectangle(q *proto.PolyFillRectangleRequest) error {
	p, _, err := c.s.painter(q.Drawable, q.Gc)
	if err != nil {
		return err
	}

	for _, rc := range q.Rectangles {
		p.fill(rect{int(rc.X), int(rc.Y), int(rc.X) + int(rc.Width), int(rc.Y) + int(rc.Height)})
	}

	return nil
}

func (c *client) FillPoly(q *proto.FillPolyRequest) error {
	p, g, err := c.s.painter(q.Drawable, q.Gc)
	if err != nil {
		return err
	}

	if q.Shape > proto.PolyShapeConvex {
		return bad(proto.BadValue, uint32(q.Shape))
	}

	points, err := path(q.Points, q.CoordinateMode)
	if err != nil {
		return err
	}

	p.region(polyRegion(points, g.fillRule == proto.FillRuleWinding, p.local()))

	return nil
}

func (s *Server) copy(c *client, opcode uint8, srcID, dstID proto.Drawable, gid proto.Gcontext, sx, sy, dx, dy, width, height int, plane uint32) error {
	src, sw, err := s.drawable(srcID)
	if err != nil {
		return err
	}

	p, g, err := s.painter(dstID, gid)
	if err != nil {
		return err
	}

	if sw != nil && sw.class == proto.WindowClassInputOnly {
		return bad(proto.BadMatch, 0)
	}

	depth := src.depth
	if sw != nil {
		depth = sw.depth
	}

	if plane == 0 && depth != p.depth {
		return bad(proto.BadMatch, 0)
	}

	if plane != 0 && (plane&(plane-1) != 0 || plane > depthMask(depth)) {
		return bad(proto.BadValue, plane)
	}

	sox, soy := 0, 0
	have := rectRegion(src.bounds())

	if sw != nil {
		sox, soy = sw.ox, sw.oy
		have = sw.vis

		if g.subwindowMode == proto.SubwindowModeIncludeInferiors {
			have = sw.inner
		}
	}

	from := rect{sox + sx, soy + sy, sox + sx + width, soy + sy + height}
	to := rect{p.ox + dx, p.oy + dy, p.ox + dx + width, p.oy + dy + height}
	offX, offY := from.x0-to.x0, from.y0-to.y0

	shift := have.intersect(rectRegion(from)).translate(-offX, -offY)
	missing := p.clip.intersect(rectRegion(to)).subtract(shift)

	p.clip, p.bounded = p.clip.intersect(shift), false

	if need := p.bounds(); !need.empty() {
		stride := need.x1 - need.x0
		buf := s.scratch(stride * (need.y1 - need.y0))
		fg, bg := g.fg&depthMask(p.depth), g.bg&depthMask(p.depth)

		for _, rc := range shift.intersect(rectRegion(need)).rects() {
			for y := rc.y0; y < rc.y1; y++ {
				row := buf[(y-need.y0)*stride+rc.x0-need.x0:][:rc.x1-rc.x0]
				copy(row, src.pix[(y+offY)*src.width+rc.x0+offX:])

				if plane == 0 {
					continue
				}

				for i, v := range row {
					if v&plane != 0 {
						row[i] = fg
					} else {
						row[i] = bg
					}
				}
			}
		}

		p.blit(buf, stride, need.x0-p.ox, need.y0-p.oy, stride, need.y1-need.y0)
	}

	if !missing.empty() && p.win != nil {
		s.clear(p.win, missing)
	}

	if !g.graphicsExposures {
		return nil
	}

	rects := missing.rects()
	if len(rects) == 0 {
		c.send(&proto.NoExposureEvent{Drawable: dstID, MajorOpcode: opcode})
		return nil
	}

	for i, rc := range rects {
		c.send(&proto.GraphicsExposureEvent{
			Drawable: dstID, X: uint16(rc.x0 - p.ox), Y: uint16(rc.y0 - p.oy), Width: uint16(rc.x1 - rc.x0), Height: uint16(rc.y1 - rc.y0),
			Count: uint16(len(rects) - 1 - i), MajorOpcode: opcode,
		})
	}

	return nil
}

func (c *client) CopyArea(q *proto.CopyAreaRequest) error {
	return c.s.copy(c, proto.OpCopyArea, q.SrcDrawable, q.DstDrawable, q.Gc, int(q.SrcX), int(q.SrcY), int(q.DstX), int(q.DstY), int(q.Width), int(q.Height), 0)
}

func (c *client) CopyPlane(q *proto.CopyPlaneRequest) error {
	if q.BitPlane == 0 {
		return bad(proto.BadValue, 0)
	}

	return c.s.copy(c, proto.OpCopyPlane, q.SrcDrawable, q.DstDrawable, q.Gc, int(q.SrcX), int(q.SrcY), int(q.DstX), int(q.DstY), int(q.Width), int(q.Height), q.BitPlane)
}

func (c *client) QueryBestSize(q *proto.QueryBestSizeRequest) (*proto.QueryBestSizeReply, error) {
	if _, _, err := c.s.drawable(q.Drawable); err != nil {
		return nil, err
	}

	if q.Class > proto.QueryShapeOfFastestStipple {
		return nil, bad(proto.BadValue, uint32(q.Class))
	}

	return &proto.QueryBestSizeReply{Width: q.Width, Height: q.Height}, nil
}

const arcTolerance = 0.02

type arcShape struct {
	cx, cy, rx, ry float64
	start, sweep   float64
	full           bool
}

func newArc(a proto.Arc) arcShape {
	rx, ry := float64(a.Width)/2, float64(a.Height)/2
	sh := arcShape{cx: float64(a.X) + rx, cy: float64(a.Y) + ry, rx: rx, ry: ry}

	extent := max(min(float64(a.Angle2), 360*64), -360*64)
	sh.full = math.Abs(extent) == 360*64
	sh.start = float64(a.Angle1) / 64 * math.Pi / 180
	sh.sweep = extent / 64 * math.Pi / 180

	return sh
}

func (sh arcShape) at(t float64) fpoint {
	return fpoint{sh.cx + sh.rx*math.Cos(t), sh.cy - sh.ry*math.Sin(t)}
}

func (sh arcShape) steps() int {
	step := math.Sqrt(8 * arcTolerance / max(sh.rx, sh.ry, 1))
	return max(8, int(math.Ceil(math.Abs(sh.sweep)/step)))
}

func (sh arcShape) points(offset float64) []fpoint {
	n := sh.steps()
	out := make([]fpoint, 0, n+1)

	for i := range n + 1 {
		t := sh.start + sh.sweep*float64(i)/float64(n)
		pt := sh.at(t)

		if offset != 0 {
			nx, ny := sh.ry*math.Cos(t), -sh.rx*math.Sin(t)
			if length := math.Hypot(nx, ny); length > 0 {
				pt.x += nx / length * offset
				pt.y += ny / length * offset
			}
		}

		out = append(out, pt)
	}

	return out
}

func (sh arcShape) covers(x, y int) bool {
	if sh.full {
		return true
	}

	t := math.Atan2(-(float64(y)-sh.cy)/sh.ry, (float64(x)-sh.cx)/sh.rx)
	from, to := sh.start, sh.start+sh.sweep

	if sh.sweep < 0 {
		from, to = to, from
	}

	t -= math.Floor((t-from)/(2*math.Pi)) * 2 * math.Pi

	return t <= to
}

func (p *painter) thinArc(g *gc, sh arcShape) {
	if sh.rx == 0 || sh.ry == 0 {
		var points []fpoint

		for _, pt := range sh.points(0) {
			pt = fpoint{math.Round(pt.x), math.Round(pt.y)}
			if n := len(points); n == 0 || points[n-1] != pt {
				points = append(points, pt)
			}
		}

		line := *g
		line.capStyle = proto.CapStyleButt
		p.stroke(&line, points, false)

		return
	}

	within := p.local()

	var points [][2]int

	put := func(x, y int) {
		if within.contains(x, y) && sh.covers(x, y) {
			points = append(points, [2]int{x, y})
		}
	}

	low := func(v float64) int { return int(math.Ceil(v - 0.5)) }
	high := func(v float64) int { return int(math.Floor(v + 0.5)) }

	for x := max(int(math.Ceil(sh.cx-sh.rx)), within.x0); float64(x) <= sh.cx+sh.rx && x < within.x1; x++ {
		dx := float64(x) - sh.cx
		off := sh.ry * math.Sqrt(max(0, 1-dx*dx/(sh.rx*sh.rx)))

		if math.Abs(dx)*sh.ry*sh.ry <= off*sh.rx*sh.rx {
			put(x, low(sh.cy-off))
			put(x, high(sh.cy+off))
		}
	}

	for y := max(int(math.Ceil(sh.cy-sh.ry)), within.y0); float64(y) <= sh.cy+sh.ry && y < within.y1; y++ {
		dy := float64(y) - sh.cy
		off := sh.rx * math.Sqrt(max(0, 1-dy*dy/(sh.ry*sh.ry)))

		if math.Abs(dy)*sh.rx*sh.rx <= off*sh.ry*sh.ry {
			put(low(sh.cx-off), y)
			put(high(sh.cx+off), y)
		}
	}

	slices.SortFunc(points, func(a, b [2]int) int { return cmp.Or(cmp.Compare(a[1], b[1]), cmp.Compare(a[0], b[0])) })

	points = slices.Compact(points)
	if len(points) == 0 {
		return
	}

	box := rect{points[0][0], points[0][1], points[0][0] + 1, points[len(points)-1][1] + 1}
	for _, at := range points {
		box.x0, box.x1 = min(box.x0, at[0]), max(box.x1, at[0]+1)
	}

	if !p.dots(box, len(points)) {
		return
	}

	for _, at := range points {
		p.dot(at[0], at[1])
	}
}

func (p *painter) arc(g *gc, a proto.Arc) {
	sh := newArc(a)

	if g.lineStyle != proto.LineStyleSolid {
		points := sh.points(0)

		if g.lineWidth <= 1 {
			points = points[:0]

			for _, pt := range sh.points(0) {
				pt = fpoint{math.Round(pt.x), math.Round(pt.y)}
				if n := len(points); n == 0 || points[n-1] != pt {
					points = append(points, pt)
				}
			}
		}

		p.dashed(g, points, false)

		return
	}

	if g.lineWidth <= 1 {
		p.thinArc(g, sh)
		return
	}

	width := float64(g.lineWidth)
	half := width / 2
	limit := p.local()

	if sh.full {
		outer := polyRegion(sh.points(half), true, limit)

		if sh.rx > half && sh.ry > half {
			outer = outer.subtract(polyRegion(sh.points(-half), true, limit))
		}

		p.region(outer)

		return
	}

	outer, inner := sh.points(half), sh.points(-half)
	slices.Reverse(inner)

	shape := polyRegion(append(outer, inner...), true, limit)

	first, last := sh.at(sh.start), sh.at(sh.start+sh.sweep)

	switch g.capStyle {
	case proto.CapStyleRound:
		shape = shape.union(discRegion(first.x, first.y, width, limit)).union(discRegion(last.x, last.y, width, limit))
	case proto.CapStyleProjecting:
		sign := math.Copysign(half, sh.sweep)

		for i, t := range []float64{sh.start, sh.start + sh.sweep} {
			dx, dy := -sh.rx*math.Sin(t), -sh.ry*math.Cos(t)

			length := math.Hypot(dx, dy)
			if length == 0 {
				continue
			}

			dx, dy = dx/length*sign, dy/length*sign
			if i == 0 {
				dx, dy = -dx, -dy
			}

			pt := sh.at(t)
			nx, ny := -dy, dx

			shape = shape.union(polyRegion([]fpoint{{pt.x + nx, pt.y + ny}, {pt.x + nx + dx, pt.y + ny + dy}, {pt.x - nx + dx, pt.y - ny + dy}, {pt.x - nx, pt.y - ny}}, true, limit))
		}
	}

	p.region(shape)
}

func (c *client) PolyArc(q *proto.PolyArcRequest) error {
	p, g, err := c.s.painter(q.Drawable, q.Gc)
	if err != nil {
		return err
	}

	for _, a := range q.Arcs {
		p.arc(g, a)
	}

	return nil
}

func (c *client) PolyFillArc(q *proto.PolyFillArcRequest) error {
	p, g, err := c.s.painter(q.Drawable, q.Gc)
	if err != nil {
		return err
	}

	for _, a := range q.Arcs {
		sh := newArc(a)
		points := sh.points(0)

		if !sh.full && g.arcMode == proto.ArcModePieSlice {
			points = append(points, fpoint{sh.cx, sh.cy})
		}

		p.region(polyRegion(points, true, p.local()))
	}

	return nil
}
