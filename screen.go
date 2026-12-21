package iks

import (
	"image"
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	backNone = iota
	backPixel
	backPixmap
	backParentRelative
)

const visibilityNone = 0xff

type background struct {
	kind  uint8
	pixel uint32
	tile  *pixmap
}

func (s *Server) paintWith(dst *background, b background) {
	s.hold(&dst.tile, b.tile)
	*dst = b
}

func (w *window) outerRect(px, py int) rect {
	x, y := px+int(w.x), py+int(w.y)
	return rect{x, y, x + int(w.width) + 2*int(w.border), y + int(w.height) + 2*int(w.border)}
}

func (s *Server) settle() {
	for {
		for _, l := range s.locals {
			l.drain()
		}

		if s.dirty {
			s.dirty = false
			s.raiseOverlay()
			s.layout(s.root, &s.fb, rectRegion(s.fb.bounds()), s.fb.bounds(), 0, 0)
			s.settleInput()

			continue
		}

		if !slices.ContainsFunc(s.locals, (*local).pending) {
			break
		}
	}

	if s.wm != nil {
		s.wm.paint()
	}

	s.flush()
}

func (s *Server) hide(w *window) {
	if w.cv == nil && w.visibility == visibilityNone {
		return
	}

	s.unstore(w)

	w.vis, w.inner, w.edge, w.whole, w.visibility, w.cv = region{}, region{}, region{}, region{}, visibilityNone, nil

	for _, child := range w.children {
		s.hide(child)
	}
}

func (s *Server) layout(w *window, cv *canvas, avail region, within rect, px, py int) {
	if w.cv != cv {
		w.cv, w.discard = cv, true
	}

	full := w.outerRect(px, py)
	ox, oy := full.x0+int(w.border), full.y0+int(w.border)
	box := rect{ox, oy, ox + int(w.width), oy + int(w.height)}
	innerRect := rectRegion(box)

	outline := w.outline(ox, oy)
	outer := avail.intersect(outline)
	inner := outer.intersect(innerRect)
	edge := outer.subtract(innerRect)

	if sh := w.shape[proto.ShapeSKClip]; sh != nil {
		inner = inner.intersect(sh.translate(ox, oy))
	}

	rest := inner

	for _, child := range slices.Backward(w.children) {
		if !child.mapped || child.class != proto.WindowClassInputOutput {
			s.hide(child)
			continue
		}

		shape := child.outline(ox+int(child.x)+int(child.border), oy+int(child.y)+int(child.border))

		if !s.offscreen(child, cv, rest.intersect(shape), ox+int(child.x), oy+int(child.y)) {
			s.unstore(child)
			s.layout(child, cv, rest, box.intersect(within), ox, oy)
		}

		rest = rest.subtract(shape)
	}

	exposed, edgeExposed := rest, edge

	if ox == w.ox && oy == w.oy && !w.discard {
		exposed = rest.subtract(w.vis)
		edgeExposed = edge.subtract(w.edge)
	}

	w.ox, w.oy, w.vis, w.inner, w.edge, w.whole, w.discard = ox, oy, rest, inner, edge, outer, false

	state := uint8(proto.VisibilityPartiallyObscured)

	switch {
	case outer.empty():
		state = proto.VisibilityFullyObscured
	case outer.equal(outline.intersect(rectRegion(within))):
		state = proto.VisibilityUnobscured
	}

	if state != w.visibility {
		w.visibility = state
		w.send(proto.EventMaskVisibilityChange, &proto.VisibilityNotifyEvent{Window: w.id, State: state})
	}

	if !edgeExposed.empty() {
		s.paint(w, w.attr.border, edgeExposed, ox, oy)
	}

	if !exposed.empty() {
		s.clear(w, exposed)
		s.expose(w, exposed)
	}
}

func (s *Server) canvas(w *window) *canvas {
	if w.cv != nil {
		return w.cv
	}

	return &s.fb
}

func (s *Server) touched(cv *canvas, r rect) {
	if cv == &s.fb {
		s.damaged(r)
	}

	if len(s.damages) == 0 && len(s.stores) == 0 {
		return
	}

	s.soil(cv, r)
}

func (s *Server) paint(w *window, bg background, r region, tx, ty int) {
	p := &painter{dst: s.canvas(w), clip: r, function: proto.GXCopy, planes: depthMask(w.depth), depth: w.depth, fg: bg.pixel, s: s}

	if bg.kind == backPixmap {
		p.style, p.tile, p.tx, p.ty = proto.FillStyleTiled, bg.tile, tx, ty
	}

	p.fill(r.bounds())
}

func (s *Server) clear(w *window, r region) bool {
	from, tx, ty := w, w.ox, w.oy
	for from.attr.back.kind == backParentRelative && from.parent != nil {
		tx, ty = tx-int(from.border)-int(from.x), ty-int(from.border)-int(from.y)
		from = from.parent
	}

	if from.attr.back.kind != backPixel && from.attr.back.kind != backPixmap {
		return false
	}

	s.paint(w, from.attr.back, r, tx, ty)

	return true
}

func (s *Server) expose(w *window, r region) {
	rects := r.rects()

	for i, rc := range rects {
		w.send(proto.EventMaskExposure, &proto.ExposeEvent{
			Window: w.id, X: uint16(rc.x0 - w.ox), Y: uint16(rc.y0 - w.oy), Width: uint16(rc.x1 - rc.x0), Height: uint16(rc.y1 - rc.y0),
			Count: uint16(len(rects) - 1 - i),
		})
	}
}

func (s *Server) damaged(r rect) {
	r = r.intersect(s.fb.bounds())
	if r.empty() {
		return
	}

	if s.damage.empty() {
		s.damage = r
	} else {
		s.damage = rect{min(s.damage.x0, r.x0), min(s.damage.y0, r.y0), max(s.damage.x1, r.x1), max(s.damage.y1, r.y1)}
	}

	s.stale = true
}

func (s *Server) announce() {
	if s.stale {
		s.stale = false
		s.signal()
	}
}

func (s *Server) signal() {
	if s.ended {
		return
	}

	select {
	case s.updates <- struct{}{}:
	default:
	}
}

func (s *Server) Updates() <-chan struct{} {
	return s.updates
}

func (s *Server) Frame(f func(pix []uint32, width, height int, damage image.Rectangle)) {
	s.mu.Lock()
	defer s.mu.Unlock()

	d := s.damage
	s.damage = rect{}

	f(s.fb.pix, s.fb.width, s.fb.height, image.Rect(d.x0, d.y0, d.x1, d.y1))
}

func (s *Server) Windows() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	n := 0

	for _, w := range s.root.children {
		if w.mapped && w != s.overlay {
			n++
		}
	}

	return n
}

func (s *Server) Pointer() (x, y int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return int(s.pointer.x), int(s.pointer.y)
}

func (c *client) ClearArea(q *proto.ClearAreaRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	if w.class == proto.WindowClassInputOnly {
		return bad(proto.BadMatch, 0)
	}

	x, y, width, height := int(q.X), int(q.Y), int(q.Width), int(q.Height)

	if width == 0 {
		width = int(w.width) - x
	}

	if height == 0 {
		height = int(w.height) - y
	}

	r := w.vis.intersect(rectRegion(rect{w.ox + x, w.oy + y, w.ox + x + width, w.oy + y + height}))
	if r.empty() {
		return nil
	}

	s.clear(w, r)

	if q.Exposures {
		s.expose(w, r)
	}

	return nil
}
