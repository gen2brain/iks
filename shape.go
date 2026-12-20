package iks

import (
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

func (w *window) defaultShape(kind proto.ShapeKind) rect {
	if kind == proto.ShapeSKClip {
		return rect{0, 0, int(w.width), int(w.height)}
	}

	b := int(w.border)

	return rect{-b, -b, int(w.width) + b, int(w.height) + b}
}

func (w *window) shapeRegion(kind proto.ShapeKind) region {
	if sh := w.shape[kind]; sh != nil {
		return *sh
	}

	return rectRegion(w.defaultShape(kind))
}

func (w *window) outline(ox, oy int) region {
	full := rectRegion(w.defaultShape(proto.ShapeSKBounding)).translate(ox, oy)
	if sh := w.shape[proto.ShapeSKBounding]; sh != nil {
		return full.intersect(sh.translate(ox, oy))
	}

	return full
}

func (w *window) hit(x, y int) bool {
	if !w.defaultShape(proto.ShapeSKBounding).contains(x, y) {
		return false
	}

	for _, kind := range []proto.ShapeKind{proto.ShapeSKBounding, proto.ShapeSKInput} {
		if sh := w.shape[kind]; sh != nil && !sh.contains(x, y) {
			return false
		}
	}

	return true
}

func (r rect) contains(x, y int) bool {
	return x >= r.x0 && x < r.x1 && y >= r.y0 && y < r.y1
}

func (s *Server) shapeTarget(id proto.Window, kind proto.ShapeKind) (*window, error) {
	w, err := s.window(id)
	if err != nil {
		return nil, err
	}

	if kind > proto.ShapeSKInput {
		return nil, bad(proto.BadValue, uint32(kind))
	}

	return w, nil
}

func (s *Server) setShape(w *window, kind proto.ShapeKind, op proto.ShapeOp, src *region) error {
	if op > proto.ShapeSOInvert {
		return bad(proto.BadValue, uint32(op))
	}

	if w.parent == nil {
		return nil
	}

	dst := w.shape[kind]

	switch op {
	case proto.ShapeSOSet:
		dst = src
	case proto.ShapeSOUnion:
		if dst != nil && src != nil {
			u := dst.union(*src)
			dst = &u
		} else {
			dst = nil
		}
	case proto.ShapeSOIntersect:
		if dst != nil && src != nil {
			i := dst.intersect(*src)
			dst = &i
		} else if dst == nil {
			dst = src
		}
	case proto.ShapeSOSubtract:
		if src == nil {
			dst = &region{}
		} else {
			d := w.shapeRegion(kind).subtract(*src)
			dst = &d
		}
	case proto.ShapeSOInvert:
		switch {
		case dst == nil:
			dst = &region{}
		case src == nil:
			d := rectRegion(w.defaultShape(kind)).subtract(*dst)
			dst = &d
		default:
			d := src.subtract(*dst)
			dst = &d
		}
	default:
		return bad(proto.BadValue, uint32(op))
	}

	w.shape[kind] = dst
	s.dirty = true

	ext := w.defaultShape(kind)
	if dst != nil {
		ext = dst.bounds()
	}

	for _, c := range w.shapeSelects {
		c.send(&proto.ShapeNotifyEvent{
			ShapeKind: kind, AffectedWindow: w.id, ExtentsX: int16(ext.x0), ExtentsY: int16(ext.y0),
			ExtentsWidth: uint16(ext.x1 - ext.x0), ExtentsHeight: uint16(ext.y1 - ext.y0), ServerTime: s.now(), Shaped: dst != nil,
		})
	}

	return nil
}

func (c *client) ShapeQueryVersion(q *proto.ShapeQueryVersionRequest) (*proto.ShapeQueryVersionReply, error) {
	return &proto.ShapeQueryVersionReply{MajorVersion: 1, MinorVersion: 1}, nil
}

func (c *client) ShapeRectangles(q *proto.ShapeRectanglesRequest) error {
	w, err := c.s.shapeTarget(q.DestinationWindow, q.DestinationKind)
	if err != nil {
		return err
	}

	if q.Ordering > proto.ClipOrderingYXBanded {
		return bad(proto.BadValue, uint32(q.Ordering))
	}

	src := wireRects(q.Rectangles, int(q.XOffset), int(q.YOffset))

	return c.s.setShape(w, q.DestinationKind, q.Operation, &src)
}

func (c *client) ShapeMask(q *proto.ShapeMaskRequest) error {
	s := c.s

	w, err := s.shapeTarget(q.DestinationWindow, q.DestinationKind)
	if err != nil {
		return err
	}

	if q.SourceBitmap == proto.PixmapNone {
		return s.setShape(w, q.DestinationKind, q.Operation, nil)
	}

	pm, err := s.pixmap(q.SourceBitmap)
	if err != nil {
		return err
	}

	if pm.depth != 1 {
		return bad(proto.BadMatch, 0)
	}

	src, err := bitmapRegion(pm)
	if err != nil {
		return err
	}

	src = src.translate(int(q.XOffset), int(q.YOffset))

	return s.setShape(w, q.DestinationKind, q.Operation, &src)
}

func (c *client) ShapeCombine(q *proto.ShapeCombineRequest) error {
	s := c.s

	w, err := s.shapeTarget(q.DestinationWindow, q.DestinationKind)
	if err != nil {
		return err
	}

	from, err := s.shapeTarget(q.SourceWindow, q.SourceKind)
	if err != nil {
		return err
	}

	if from.shape[q.SourceKind] == nil {
		return s.setShape(w, q.DestinationKind, q.Operation, nil)
	}

	src := from.shape[q.SourceKind].translate(int(q.XOffset), int(q.YOffset))

	return s.setShape(w, q.DestinationKind, q.Operation, &src)
}

func (c *client) ShapeOffset(q *proto.ShapeOffsetRequest) error {
	s := c.s

	w, err := s.shapeTarget(q.DestinationWindow, q.DestinationKind)
	if err != nil {
		return err
	}

	if w.shape[q.DestinationKind] == nil {
		return nil
	}

	moved := w.shape[q.DestinationKind].translate(int(q.XOffset), int(q.YOffset))

	return s.setShape(w, q.DestinationKind, proto.ShapeSOSet, &moved)
}

func (c *client) ShapeQueryExtents(q *proto.ShapeQueryExtentsRequest) (*proto.ShapeQueryExtentsReply, error) {
	w, err := c.s.window(q.DestinationWindow)
	if err != nil {
		return nil, err
	}

	b, cl := w.shapeRegion(proto.ShapeSKBounding).bounds(), w.shapeRegion(proto.ShapeSKClip).bounds()

	return &proto.ShapeQueryExtentsReply{
		BoundingShaped: w.shape[proto.ShapeSKBounding] != nil, ClipShaped: w.shape[proto.ShapeSKClip] != nil,
		BoundingShapeExtentsX: int16(b.x0), BoundingShapeExtentsY: int16(b.y0),
		BoundingShapeExtentsWidth: uint16(b.x1 - b.x0), BoundingShapeExtentsHeight: uint16(b.y1 - b.y0),
		ClipShapeExtentsX: int16(cl.x0), ClipShapeExtentsY: int16(cl.y0),
		ClipShapeExtentsWidth: uint16(cl.x1 - cl.x0), ClipShapeExtentsHeight: uint16(cl.y1 - cl.y0),
	}, nil
}

func (c *client) ShapeSelectInput(q *proto.ShapeSelectInputRequest) error {
	w, err := c.s.window(q.DestinationWindow)
	if err != nil {
		return err
	}

	w.shapeSelects = slices.DeleteFunc(w.shapeSelects, func(o *client) bool { return o == c })

	if q.Enable {
		w.shapeSelects = append(w.shapeSelects, c)
	}

	return nil
}

func (c *client) ShapeInputSelected(q *proto.ShapeInputSelectedRequest) (*proto.ShapeInputSelectedReply, error) {
	w, err := c.s.window(q.DestinationWindow)
	if err != nil {
		return nil, err
	}

	return &proto.ShapeInputSelectedReply{Enabled: slices.Contains(w.shapeSelects, c)}, nil
}

func (c *client) ShapeGetRectangles(q *proto.ShapeGetRectanglesRequest) (*proto.ShapeGetRectanglesReply, error) {
	w, err := c.s.shapeTarget(q.Window, q.SourceKind)
	if err != nil {
		return nil, err
	}

	reply := &proto.ShapeGetRectanglesReply{Ordering: proto.ClipOrderingYXBanded}

	for _, rc := range w.shapeRegion(q.SourceKind).rects() {
		reply.Rectangles = append(reply.Rectangles, proto.Rectangle{X: int16(rc.x0), Y: int16(rc.y0), Width: uint16(rc.x1 - rc.x0), Height: uint16(rc.y1 - rc.y0)})
	}

	return reply, nil
}
