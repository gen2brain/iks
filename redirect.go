package iks

import (
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

type redirect struct {
	c      *client
	manual bool
}

func manualRedirect(r redirect) bool { return r.manual }

func (s *Server) redirected(w *window) bool {
	return w.parent != nil && w != s.overlay && (len(w.redirects) > 0 || len(w.parent.subs) > 0)
}

func (s *Server) manual(w *window) bool {
	return slices.ContainsFunc(w.redirects, manualRedirect) || w.parent != nil && slices.ContainsFunc(w.parent.subs, manualRedirect)
}

func (s *Server) offscreen(w *window, host *canvas, seen region, x, y int) bool {
	if !s.redirected(w) {
		return false
	}

	width, height := int(w.width)+2*int(w.border), int(w.height)+2*int(w.border)
	fresh := w.store == nil || w.store.width != width || w.store.height != height

	if fresh {
		old := w.store
		if old != nil {
			old.refs++
		}

		s.unstore(w)

		size := int64(width) * int64(height)
		if width > maxPixmapSide || height > maxPixmapSide || size > maxPixmapPixels || s.pixels+size > maxPixels {
			if old != nil {
				s.unref(old)
			}

			return false
		}

		s.pixels += size
		w.store = &pixmap{refs: 1, canvas: newCanvas(width, height, w.depth)}
		s.stores = append(s.stores, w)

		if old != nil {
			if w.cv == &old.canvas && w.ox == int(w.border) {
				for y := range min(height, old.height) {
					copy(w.store.pix[y*width:][:min(width, old.width)], old.pix[y*old.width:])
				}

				w.retarget(&old.canvas, &w.store.canvas)
			}

			s.unref(old)
		}
	}

	moved := fresh || host != w.host || x != w.sx || y != w.sy || !seen.equal(w.seen)
	w.host, w.seen, w.sx, w.sy = host, seen, x, y

	s.layout(w, &w.store.canvas, rectRegion(w.store.bounds()), w.store.bounds(), -int(w.x), -int(w.y))

	auto := !s.manual(w)
	if auto && (moved || !w.auto) {
		s.soil(&w.store.canvas, w.store.bounds())
	}

	w.auto = auto

	return true
}

func (w *window) retarget(from, to *canvas) {
	if w.cv == from {
		w.cv = to
	}

	for _, child := range w.children {
		child.retarget(from, to)
	}
}

func (s *Server) unstore(w *window) {
	if w.store == nil {
		return
	}

	s.unref(w.store)
	w.store, w.host, w.seen, w.auto = nil, nil, region{}, false
	s.stores = slices.DeleteFunc(s.stores, func(o *window) bool { return o == w })
}

func (s *Server) soil(cv *canvas, r rect) {
	if r = r.intersect(cv.bounds()); r.empty() {
		return
	}

	if cv.dirt.empty() {
		cv.dirt = r
		s.soiled = append(s.soiled, cv)

		return
	}

	cv.dirt = rect{min(cv.dirt.x0, r.x0), min(cv.dirt.y0, r.y0), max(cv.dirt.x1, r.x1), max(cv.dirt.y1, r.y1)}
}

func (s *Server) flush() {
	for len(s.soiled) > 0 {
		list := s.soiled
		s.soiled = nil

		for _, cv := range list {
			d := cv.dirt
			cv.dirt = rect{}

			s.harm(cv, rectRegion(d))
			s.present(cv, d)
		}
	}
}

func (s *Server) present(cv *canvas, d rect) {
	for _, w := range s.stores {
		if &w.store.canvas != cv || !w.auto {
			continue
		}

		clip := w.seen.intersectRect(rect{d.x0 + w.sx, d.y0 + w.sy, d.x1 + w.sx, d.y1 + w.sy})
		if clip.empty() {
			continue
		}

		for _, rc := range clip.rects() {
			for y := rc.y0; y < rc.y1; y++ {
				copy(w.host.pix[y*w.host.width+rc.x0:y*w.host.width+rc.x1], cv.pix[(y-w.sy)*cv.width+rc.x0-w.sx:])
			}
		}

		s.touched(w.host, clip.bounds())
	}
}

func (s *Server) shows(w *window, x, y int) bool {
	ax, ay := w.origin()
	x, y = x-ax+w.ox, y-ay+w.oy

	return w.vis.contains(x, y) || w.inner.contains(x, y)
}

func (s *Server) raiseOverlay() {
	if s.overlay == nil {
		return
	}

	list := s.root.children
	if list[len(list)-1] == s.overlay {
		return
	}

	list = slices.DeleteFunc(list, func(o *window) bool { return o == s.overlay })
	s.root.children = append(list, s.overlay)
}

func (s *Server) newOverlay() {
	w := &window{
		id: overlayID, parent: s.root, width: s.root.width, height: s.root.height, depth: s.root.depth,
		class: proto.WindowClassInputOutput, visual: s.root.visual, visibility: visibilityNone,
	}
	w.attr = defaultAttributes()
	w.attr.overrideRedirect = true
	w.attr.colormap = s.root.attr.colormap

	s.root.children = append(s.root.children, w)
	s.res[uint32(w.id)] = w
	s.windows++
	s.overlay = w

	s.root.send(proto.EventMaskSubstructureNotify, &proto.CreateNotifyEvent{
		Parent: rootID, Window: w.id, Width: w.width, Height: w.height, OverrideRedirect: true,
	})

	s.mapWindow(nil, w)
}

func (s *Server) releaseOverlay(c *client) bool {
	at := slices.Index(s.overlayUsers, c)
	if at < 0 {
		return false
	}

	s.overlayUsers = slices.Delete(s.overlayUsers, at, at+1)

	if len(s.overlayUsers) == 0 && s.overlay != nil {
		s.destroy(s.overlay)
	}

	return true
}

func (s *Server) compositeForget(c *client) {
	mine := func(r redirect) bool { return r.c == c }

	for _, r := range s.res {
		if w, ok := r.(*window); ok {
			w.redirects = slices.DeleteFunc(w.redirects, mine)
			w.subs = slices.DeleteFunc(w.subs, mine)
		}
	}

	s.releaseOverlay(c)
	s.dirty = true
}

func (c *client) CompositeQueryVersion(q *proto.CompositeQueryVersionRequest) (*proto.CompositeQueryVersionReply, error) {
	reply := &proto.CompositeQueryVersionReply{MinorVersion: 4}
	if q.ClientMajorVersion == 0 {
		reply.MinorVersion = min(reply.MinorVersion, q.ClientMinorVersion)
	}

	return reply, nil
}

func (c *client) redirect(id proto.Window, update uint8, subwindows bool) error {
	s := c.s

	w, err := s.window(id)
	if err != nil {
		return err
	}

	if update > proto.CompositeRedirectManual {
		return bad(proto.BadValue, uint32(update))
	}

	manual := update == proto.CompositeRedirectManual

	if subwindows {
		if manual && (slices.ContainsFunc(w.subs, manualRedirect) ||
			slices.ContainsFunc(w.children, func(o *window) bool { return slices.ContainsFunc(o.redirects, manualRedirect) })) {
			return bad(proto.BadAccess, 0)
		}

		w.subs = append(w.subs, redirect{c, manual})
		s.dirty = true

		return nil
	}

	if w == s.overlay {
		return nil
	}

	if w.parent == nil {
		return bad(proto.BadMatch, 0)
	}

	if manual && s.manual(w) {
		return bad(proto.BadAccess, 0)
	}

	w.redirects = append(w.redirects, redirect{c, manual})
	s.dirty = true

	return nil
}

func (c *client) unredirect(id proto.Window, update uint8, subwindows bool) error {
	s := c.s

	w, err := s.window(id)
	if err != nil {
		return err
	}

	list := &w.redirects
	if subwindows {
		list = &w.subs
	}

	at := slices.Index(*list, redirect{c, update == proto.CompositeRedirectManual})
	if at < 0 || update > proto.CompositeRedirectManual {
		return bad(proto.BadValue, uint32(id))
	}

	*list = slices.Delete(*list, at, at+1)
	s.dirty = true

	return nil
}

func (c *client) CompositeRedirectWindow(q *proto.CompositeRedirectWindowRequest) error {
	return c.redirect(q.Window, q.Update, false)
}

func (c *client) CompositeRedirectSubwindows(q *proto.CompositeRedirectSubwindowsRequest) error {
	return c.redirect(q.Window, q.Update, true)
}

func (c *client) CompositeUnredirectWindow(q *proto.CompositeUnredirectWindowRequest) error {
	return c.unredirect(q.Window, q.Update, false)
}

func (c *client) CompositeUnredirectSubwindows(q *proto.CompositeUnredirectSubwindowsRequest) error {
	return c.unredirect(q.Window, q.Update, true)
}

func (c *client) CompositeCreateRegionFromBorderClip(q *proto.CompositeCreateRegionFromBorderClipRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	return c.newRegion(q.Region, w.whole.translate(-w.ox, -w.oy))
}

func (c *client) CompositeNameWindowPixmap(q *proto.CompositeNameWindowPixmapRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	if !w.viewable() {
		return bad(proto.BadMatch, 0)
	}

	if err := c.fresh(uint32(q.Pixmap)); err != nil {
		return err
	}

	if w.store == nil {
		return bad(proto.BadMatch, 0)
	}

	w.store.refs++
	s.res[uint32(q.Pixmap)] = w.store

	return nil
}

func (c *client) CompositeGetOverlayWindow(q *proto.CompositeGetOverlayWindowRequest) (*proto.CompositeGetOverlayWindowReply, error) {
	s := c.s

	if _, err := s.window(q.Window); err != nil {
		return nil, err
	}

	if s.overlay == nil {
		s.newOverlay()
	}

	if !slices.Contains(s.overlayUsers, c) {
		s.overlayUsers = append(s.overlayUsers, c)
	}

	return &proto.CompositeGetOverlayWindowReply{OverlayWin: overlayID}, nil
}

func (c *client) CompositeReleaseOverlayWindow(q *proto.CompositeReleaseOverlayWindowRequest) error {
	if _, err := c.s.window(q.Window); err != nil {
		return err
	}

	if !c.s.releaseOverlay(c) {
		return bad(proto.BadMatch, 0)
	}

	return nil
}
