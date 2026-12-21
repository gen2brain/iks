package iks

import (
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	exclusiveMasks = proto.EventMaskSubstructureRedirect | proto.EventMaskResizeRedirect | proto.EventMaskButtonPress
	allEventMasks  = 0x1ffffff
	propagateMasks = proto.EventMaskKeyPress | proto.EventMaskKeyRelease | proto.EventMaskButtonPress | proto.EventMaskButtonRelease |
		proto.EventMaskPointerMotion | proto.EventMaskButton1Motion | proto.EventMaskButton2Motion | proto.EventMaskButton3Motion |
		proto.EventMaskButton4Motion | proto.EventMaskButton5Motion | proto.EventMaskButtonMotion
	inputOnlyAttributes = proto.CWWinGravity | proto.CWOverrideRedirect | proto.CWEventMask | proto.CWDontPropagate | proto.CWCursor
)

type colormap struct {
	id     proto.Colormap
	visual proto.Visualid
}

func visualDepth(id proto.Visualid) uint8 {
	switch id {
	case visualID:
		return 24
	case argbVisual:
		return 32
	}

	return 0
}

type selected struct {
	c    *client
	mask uint32
}

type attributes struct {
	back             background
	border           background
	bitGravity       uint8
	winGravity       uint8
	backingStore     uint8
	backingPlanes    uint32
	backingPixel     uint32
	overrideRedirect bool
	saveUnder        bool
	doNotPropagate   uint32
	colormap         proto.Colormap
	cursor           *cursor
}

type window struct {
	id           proto.Window
	parent       *window
	children     []*window
	x, y         int16
	width        uint16
	height       uint16
	border       uint16
	depth        uint8
	class        uint16
	visual       proto.Visualid
	mapped       bool
	dead         bool
	attr         attributes
	selects      []selected
	props        []*property
	grabs        []*passiveGrab
	shape        [3]*region
	xi           []xiSelect
	xiCursor     *cursor
	shapeSelects []*client
	pictures     []*picture

	redirects []redirect
	subs      []redirect
	store     *pixmap
	host      *canvas
	seen      region
	sx, sy    int
	auto      bool

	cv         *canvas
	whole      region
	ox, oy     int
	vis        region
	inner      region
	edge       region
	discard    bool
	visibility uint8
}

func defaultAttributes() attributes {
	return attributes{border: background{kind: backPixel}, bitGravity: proto.GravityBitForget, winGravity: proto.GravityNorthWest, backingPlanes: ^uint32(0)}
}

func (s *Server) window(id proto.Window) (*window, error) {
	if w, ok := s.res[uint32(id)].(*window); ok {
		return w, nil
	}

	return nil, bad(proto.BadWindow, uint32(id))
}

func (w *window) allMasks() uint32 {
	var mask uint32
	for _, sel := range w.selects {
		mask |= sel.mask
	}

	return mask
}

func (w *window) mask(c *client) uint32 {
	for _, sel := range w.selects {
		if sel.c == c {
			return sel.mask
		}
	}

	return 0
}

func (w *window) selector(mask uint32) *client {
	for _, sel := range w.selects {
		if sel.mask&mask != 0 {
			return sel.c
		}
	}

	return nil
}

func (w *window) send(mask uint32, ev proto.Event) bool {
	sent := false

	for _, sel := range w.selects {
		if sel.mask&mask != 0 {
			sel.c.send(ev)
			sent = true
		}
	}

	return sent
}

func (w *window) notify(event func(proto.Window) proto.Event) {
	w.send(proto.EventMaskStructureNotify, event(w.id))

	if w.parent != nil {
		w.parent.send(proto.EventMaskSubstructureNotify, event(w.parent.id))
	}
}

func (w *window) viewable() bool {
	for ; w != nil; w = w.parent {
		if !w.mapped {
			return false
		}
	}

	return true
}

func (w *window) origin() (int, int) {
	x, y := 0, 0
	for ; w != nil; w = w.parent {
		x += int(w.x) + int(w.border)
		y += int(w.y) + int(w.border)
	}

	return x, y
}

func (w *window) index() int {
	return slices.Index(w.parent.children, w)
}

func (w *window) inferior(of *window) bool {
	for p := w.parent; p != nil; p = p.parent {
		if p == of {
			return true
		}
	}

	return false
}

func (w *window) childAt(x, y int) *window {
	for _, child := range slices.Backward(w.children) {
		if !child.mapped {
			continue
		}

		if child.hit(x-int(child.x)-int(child.border), y-int(child.y)-int(child.border)) {
			return child
		}
	}

	return nil
}

func (s *Server) pointerWindow() *window {
	w := s.root
	x, y := int(s.pointer.x), int(s.pointer.y)

	for {
		child := w.childAt(x, y)
		if child == nil {
			return w
		}

		x -= int(child.x) + int(child.border)
		y -= int(child.y) + int(child.border)
		w = child
	}
}

func overlaps(a, b *window) bool {
	if !a.mapped || !b.mapped {
		return false
	}

	ax, ay, bx, by := int(a.x), int(a.y), int(b.x), int(b.y)
	aw, ah := int(a.width)+2*int(a.border), int(a.height)+2*int(a.border)
	bw, bh := int(b.width)+2*int(b.border), int(b.height)+2*int(b.border)

	return ax < bx+bw && bx < ax+aw && ay < by+bh && by < ay+ah
}

func (s *Server) unselect(w *window, c *client) {
	w.selects = slices.DeleteFunc(w.selects, func(sel selected) bool { return sel.c == c })
	w.shapeSelects = slices.DeleteFunc(w.shapeSelects, func(o *client) bool { return o == c })
	w.xi = slices.DeleteFunc(w.xi, func(sel xiSelect) bool { return sel.c == c })

	for _, child := range w.children {
		s.unselect(child, c)
	}
}

func (s *Server) selectInput(c *client, w *window, mask uint32) error {
	if m := s.wm; m != nil && m.active && c != m.c && w == s.root && mask&proto.EventMaskSubstructureRedirect != 0 {
		m.stop()
	}

	for _, sel := range w.selects {
		if sel.c != c && sel.mask&mask&exclusiveMasks != 0 {
			return bad(proto.BadAccess, 0)
		}
	}

	w.selects = slices.DeleteFunc(w.selects, func(sel selected) bool { return sel.c == c })

	if mask != 0 {
		w.selects = append(w.selects, selected{c, mask})
	}

	if w == s.root {
		s.resumeWM()
	}

	return nil
}

func (s *Server) setAttributes(c *client, w *window, q *proto.ChangeWindowAttributesRequest) error {
	if q.ValueMask&^(proto.CWCursor<<1-1) != 0 {
		return bad(proto.BadValue, q.ValueMask)
	}

	if w.class == proto.WindowClassInputOnly && q.ValueMask&^inputOnlyAttributes != 0 {
		return bad(proto.BadMatch, 0)
	}

	mask := q.ValueMask

	var back, border *pixmap

	if mask&proto.CWBackPixmap != 0 && q.BackgroundPixmap > proto.BackPixmapParentRelative {
		p, err := s.pixmap(q.BackgroundPixmap)
		if err != nil {
			return err
		}

		if p.depth != w.depth {
			return bad(proto.BadMatch, 0)
		}

		back = p
	}

	if mask&proto.CWBorderPixmap != 0 && q.BorderPixmap != proto.PixmapNone {
		p, err := s.pixmap(q.BorderPixmap)
		if err != nil {
			return err
		}

		if p.depth != w.depth {
			return bad(proto.BadMatch, 0)
		}

		border = p
	}

	if mask&proto.CWBitGravity != 0 && q.BitGravity > proto.GravityStatic {
		return bad(proto.BadValue, q.BitGravity)
	}

	if mask&proto.CWWinGravity != 0 && q.WinGravity > proto.GravityStatic {
		return bad(proto.BadValue, q.WinGravity)
	}

	if mask&proto.CWBackingStore != 0 && q.BackingStore > proto.BackingStoreAlways {
		return bad(proto.BadValue, q.BackingStore)
	}

	if mask&proto.CWOverrideRedirect != 0 && q.OverrideRedirect > 1 {
		return bad(proto.BadValue, uint32(q.OverrideRedirect))
	}

	if mask&proto.CWSaveUnder != 0 && q.SaveUnder > 1 {
		return bad(proto.BadValue, uint32(q.SaveUnder))
	}

	if mask&proto.CWEventMask != 0 && q.EventMask&^allEventMasks != 0 {
		return bad(proto.BadValue, q.EventMask)
	}

	if mask&proto.CWDontPropagate != 0 && q.DoNotPropogateMask&^propagateMasks != 0 {
		return bad(proto.BadValue, q.DoNotPropogateMask)
	}

	if mask&proto.CWColormap != 0 && q.Colormap != proto.ColormapNone {
		cm, ok := s.res[uint32(q.Colormap)].(*colormap)
		if !ok {
			return bad(proto.BadColormap, uint32(q.Colormap))
		}

		if cm.visual != w.visual {
			return bad(proto.BadMatch, 0)
		}
	}

	if w.parent != nil && w.class == proto.WindowClassInputOutput {
		if mask&proto.CWColormap != 0 && q.Colormap == proto.ColormapNone && w.parent.visual != w.visual {
			return bad(proto.BadMatch, 0)
		}

		if mask&proto.CWBackPixmap != 0 && q.BackgroundPixmap == proto.BackPixmapParentRelative && w.parent.depth != w.depth {
			return bad(proto.BadMatch, 0)
		}

		if mask&proto.CWBorderPixmap != 0 && q.BorderPixmap == proto.PixmapNone && w.parent.depth != w.depth {
			return bad(proto.BadMatch, 0)
		}
	}

	var pointer *cursor

	if mask&proto.CWCursor != 0 && q.Cursor != proto.CursorNone {
		cu, err := s.cursor(q.Cursor)
		if err != nil {
			return err
		}

		pointer = cu
	}

	if mask&proto.CWEventMask != 0 {
		if err := s.selectInput(c, w, q.EventMask); err != nil {
			return err
		}
	}

	a := &w.attr

	if mask&proto.CWBackPixmap != 0 {
		switch {
		case back != nil:
			s.paintWith(&a.back, background{kind: backPixmap, tile: back})
		case q.BackgroundPixmap == proto.BackPixmapParentRelative:
			s.paintWith(&a.back, background{kind: backParentRelative})
		default:
			s.paintWith(&a.back, background{})
		}
	}

	if mask&proto.CWBackPixel != 0 {
		s.paintWith(&a.back, background{kind: backPixel, pixel: q.BackgroundPixel})
	}

	if mask&proto.CWBorderPixmap != 0 {
		if border != nil {
			s.paintWith(&a.border, background{kind: backPixmap, tile: border})
		} else if w.parent != nil {
			s.paintWith(&a.border, w.parent.attr.border)
		}
	}

	if mask&proto.CWBorderPixel != 0 {
		s.paintWith(&a.border, background{kind: backPixel, pixel: q.BorderPixel})
	}

	if mask&proto.CWBitGravity != 0 {
		a.bitGravity = uint8(q.BitGravity)
	}

	if mask&proto.CWWinGravity != 0 {
		a.winGravity = uint8(q.WinGravity)
	}

	if mask&proto.CWBackingStore != 0 {
		a.backingStore = uint8(q.BackingStore)
	}

	if mask&proto.CWBackingPlanes != 0 {
		a.backingPlanes = q.BackingPlanes
	}

	if mask&proto.CWBackingPixel != 0 {
		a.backingPixel = q.BackingPixel
	}

	if mask&proto.CWOverrideRedirect != 0 {
		a.overrideRedirect = q.OverrideRedirect != 0
	}

	if mask&proto.CWSaveUnder != 0 {
		a.saveUnder = q.SaveUnder != 0
	}

	if mask&proto.CWDontPropagate != 0 {
		a.doNotPropagate = q.DoNotPropogateMask
	}

	if mask&proto.CWCursor != 0 {
		a.cursor = pointer
	}

	if mask&proto.CWColormap != 0 {
		if q.Colormap == proto.ColormapNone && w.parent != nil {
			a.colormap = w.parent.attr.colormap
		} else if q.Colormap != proto.ColormapNone {
			a.colormap = q.Colormap
		}
	}

	return nil
}

func (c *client) CreateWindow(q *proto.CreateWindowRequest) error {
	s := c.s

	if err := c.fresh(uint32(q.Wid)); err != nil {
		return err
	}

	parent, err := s.window(q.Parent)
	if err != nil {
		return err
	}

	if s.windows >= maxWindows || parent.level() >= maxNesting {
		return bad(proto.BadAlloc, 0)
	}

	class := q.Class
	if class == proto.WindowClassCopyFromParent {
		class = parent.class
	}

	if class != proto.WindowClassInputOutput && class != proto.WindowClassInputOnly {
		return bad(proto.BadValue, uint32(q.Class))
	}

	depth := q.Depth

	if class == proto.WindowClassInputOnly {
		if depth != 0 || q.BorderWidth != 0 {
			return bad(proto.BadMatch, 0)
		}
	} else {
		if parent.class == proto.WindowClassInputOnly {
			return bad(proto.BadMatch, 0)
		}

		if depth == 0 {
			depth = parent.depth
		}

	}

	visual := q.Visual
	if visual == 0 {
		visual = parent.visual
	}

	if class == proto.WindowClassInputOutput {
		if visualDepth(visual) != depth {
			return bad(proto.BadMatch, 0)
		}

		if visual != parent.visual && q.ValueMask&proto.CWColormap == 0 {
			return bad(proto.BadMatch, 0)
		}

		if depth != parent.depth && q.ValueMask&(proto.CWBorderPixmap|proto.CWBorderPixel) == 0 {
			return bad(proto.BadMatch, 0)
		}
	} else if visualDepth(visual) == 0 {
		return bad(proto.BadMatch, 0)
	}

	if q.Width == 0 || q.Height == 0 {
		return bad(proto.BadValue, 0)
	}

	w := &window{
		id:     q.Wid,
		parent: parent,
		x:      q.X,
		y:      q.Y,
		width:  q.Width,
		height: q.Height,
		border: q.BorderWidth,
		depth:  depth,
		class:  class,
		visual: visual,
		attr:   defaultAttributes(),
	}
	w.attr.colormap = parent.attr.colormap
	s.paintWith(&w.attr.border, parent.attr.border)
	w.visibility = visibilityNone

	err = s.setAttributes(c, w, &proto.ChangeWindowAttributesRequest{
		Window:             q.Wid,
		ValueMask:          q.ValueMask,
		BackgroundPixmap:   q.BackgroundPixmap,
		BackgroundPixel:    q.BackgroundPixel,
		BorderPixmap:       q.BorderPixmap,
		BorderPixel:        q.BorderPixel,
		BitGravity:         q.BitGravity,
		WinGravity:         q.WinGravity,
		BackingStore:       q.BackingStore,
		BackingPlanes:      q.BackingPlanes,
		BackingPixel:       q.BackingPixel,
		OverrideRedirect:   q.OverrideRedirect,
		SaveUnder:          q.SaveUnder,
		EventMask:          q.EventMask,
		DoNotPropogateMask: q.DoNotPropogateMask,
		Colormap:           q.Colormap,
		Cursor:             q.Cursor,
	})
	if err != nil {
		s.paintWith(&w.attr.back, background{})
		s.paintWith(&w.attr.border, background{})

		return err
	}

	parent.children = append(parent.children, w)
	s.res[uint32(w.id)] = w
	s.windows++

	parent.send(proto.EventMaskSubstructureNotify, &proto.CreateNotifyEvent{
		Parent: parent.id, Window: w.id, X: w.x, Y: w.y, Width: w.width, Height: w.height, BorderWidth: w.border,
		OverrideRedirect: w.attr.overrideRedirect,
	})

	return nil
}

func (c *client) ChangeWindowAttributes(q *proto.ChangeWindowAttributesRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	if err := c.s.setAttributes(c, w, q); err != nil {
		return err
	}

	if q.ValueMask&(proto.CWBorderPixmap|proto.CWBorderPixel) != 0 && !w.edge.empty() {
		c.s.paint(w, w.attr.border, w.edge, w.ox, w.oy)
	}

	return nil
}

func (c *client) GetWindowAttributes(q *proto.GetWindowAttributesRequest) (*proto.GetWindowAttributesReply, error) {
	w, err := c.s.window(q.Window)
	if err != nil {
		return nil, err
	}

	state := uint8(proto.MapStateUnmapped)

	switch {
	case w.viewable():
		state = proto.MapStateViewable
	case w.mapped:
		state = proto.MapStateUnviewable
	}

	return &proto.GetWindowAttributesReply{
		BackingStore:       w.attr.backingStore,
		Visual:             w.visual,
		Class:              w.class,
		BitGravity:         w.attr.bitGravity,
		WinGravity:         w.attr.winGravity,
		BackingPlanes:      w.attr.backingPlanes,
		BackingPixel:       w.attr.backingPixel,
		SaveUnder:          w.attr.saveUnder,
		MapIsInstalled:     true,
		MapState:           state,
		OverrideRedirect:   w.attr.overrideRedirect,
		Colormap:           w.attr.colormap,
		AllEventMasks:      w.allMasks(),
		YourEventMask:      w.mask(c),
		DoNotPropagateMask: uint16(w.attr.doNotPropagate),
	}, nil
}

func (s *Server) destroy(w *window) {
	if w.parent == nil || w.dead {
		return
	}

	s.unmap(w, false)
	s.destroyTree(w)
}

func (s *Server) destroyTree(w *window) {
	for len(w.children) > 0 {
		s.destroyTree(w.children[len(w.children)-1])
	}

	w.notify(func(event proto.Window) proto.Event {
		return &proto.DestroyNotifyEvent{Event: event, Window: w.id}
	})

	for atom, sel := range s.sels {
		if sel.owner == w {
			s.selectionNotify(atom, sel, proto.XFixesSelectionEventSelectionWindowDestroy)
			sel.owner, sel.client = nil, nil
		}
	}

	for _, c := range s.clients {
		if c != nil {
			c.saveSet = slices.DeleteFunc(c.saveSet, func(o saved) bool { return o.w == w })
		}
	}

	s.unwatch(nil, w)
	s.unstore(w)
	s.undamage(w)
	s.unpresent(w)

	if w == s.overlay {
		s.overlay, s.overlayUsers = nil, nil
	}

	w.redirects, w.subs = nil, nil

	s.forget(w)

	for _, pic := range w.pictures {
		delete(s.res, uint32(pic.id))
	}

	w.pictures = nil
	w.parent.children = slices.DeleteFunc(w.parent.children, func(o *window) bool { return o == w })
	w.dead, w.mapped = true, false
	for _, p := range w.props {
		s.propBytes -= int64(len(p.data))
	}

	w.selects, w.props = nil, nil
	s.paintWith(&w.attr.back, background{})
	s.paintWith(&w.attr.border, background{})
	s.rr.selectors = slices.DeleteFunc(s.rr.selectors, func(sel rrSelect) bool { return sel.window == w.id })
	s.dirty = true
	s.windows--
	delete(s.res, uint32(w.id))
}

func (c *client) DestroyWindow(q *proto.DestroyWindowRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	c.s.destroy(w)

	return nil
}

func (c *client) DestroySubwindows(q *proto.DestroySubwindowsRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	for _, child := range slices.Clone(w.children) {
		c.s.destroy(child)
	}

	return nil
}

func (c *client) ChangeSaveSet(q *proto.ChangeSaveSetRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	if c.owns(uint32(w.id)) {
		return bad(proto.BadMatch, 0)
	}

	if q.Mode > proto.SetModeDelete {
		return bad(proto.BadValue, uint32(q.Mode))
	}

	c.saveSet = slices.DeleteFunc(c.saveSet, func(o saved) bool { return o.w == w })

	if q.Mode == proto.SetModeInsert {
		c.saveSet = append(c.saveSet, saved{w: w})
	}

	return nil
}

func (s *Server) restoreSaveSet(c *client) {
	for _, sv := range c.saveSet {
		w := sv.w

		parent := w.parent
		for parent != nil && c.owns(uint32(parent.id)) {
			parent = parent.parent
		}

		if sv.toRoot {
			parent = s.root
		}

		if parent != nil && parent != w.parent {
			if sv.unmap {
				s.unmap(w, false)
			}

			x, y := w.origin()
			px, py := parent.origin()
			s.reparent(c, w, parent, int16(x-int(w.border)-px), int16(y-int(w.border)-py))
		}

		if !sv.unmap {
			s.mapWindow(c, w)
		}
	}

	c.saveSet = nil
}

func (s *Server) reparent(c *client, w, parent *window, x, y int16) {
	was := w.mapped
	s.unmap(w, false)

	old := w.parent
	old.children = slices.DeleteFunc(old.children, func(o *window) bool { return o == w })
	parent.children = append(parent.children, w)
	w.parent, w.x, w.y = parent, x, y
	s.dirty = true

	event := func(event proto.Window) proto.Event {
		return &proto.ReparentNotifyEvent{Event: event, Window: w.id, Parent: parent.id, X: x, Y: y, OverrideRedirect: w.attr.overrideRedirect}
	}

	w.send(proto.EventMaskStructureNotify, event(w.id))
	old.send(proto.EventMaskSubstructureNotify, event(old.id))

	if parent != old {
		parent.send(proto.EventMaskSubstructureNotify, event(parent.id))
	}

	if was {
		s.mapWindow(c, w)
	}
}

func (w *window) level() int {
	n := 0

	for p := w.parent; p != nil; p = p.parent {
		n++
	}

	return n
}

func (w *window) nesting() int {
	n := 0

	for _, child := range w.children {
		n = max(n, child.nesting()+1)
	}

	return n
}

func (c *client) ReparentWindow(q *proto.ReparentWindowRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	parent, err := s.window(q.Parent)
	if err != nil {
		return err
	}

	if w.parent == nil || parent == w || parent.inferior(w) {
		return bad(proto.BadMatch, 0)
	}

	if parent.class == proto.WindowClassInputOnly && w.class != proto.WindowClassInputOnly {
		return bad(proto.BadMatch, 0)
	}

	if parent.level()+1+w.nesting() > maxNesting {
		return bad(proto.BadAlloc, 0)
	}

	s.reparent(c, w, parent, q.X, q.Y)

	return nil
}

func (s *Server) mapWindow(c *client, w *window) {
	if w.mapped || w.parent == nil {
		return
	}

	if !w.attr.overrideRedirect {
		if r := w.parent.selector(proto.EventMaskSubstructureRedirect); r != nil && r != c {
			r.send(&proto.MapRequestEvent{Parent: w.parent.id, Window: w.id})
			return
		}
	}

	w.mapped = true
	s.dirty = true

	w.notify(func(event proto.Window) proto.Event {
		return &proto.MapNotifyEvent{Event: event, Window: w.id, OverrideRedirect: w.attr.overrideRedirect}
	})
}

func (s *Server) unmap(w *window, fromConfigure bool) {
	if !w.mapped || w.parent == nil {
		return
	}

	w.mapped = false
	s.dirty = true

	w.notify(func(event proto.Window) proto.Event {
		return &proto.UnmapNotifyEvent{Event: event, Window: w.id, FromConfigure: fromConfigure}
	})

	s.revertFocus()
}

func (c *client) MapWindow(q *proto.MapWindowRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	c.s.mapWindow(c, w)

	return nil
}

func (c *client) MapSubwindows(q *proto.MapSubwindowsRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	for _, child := range slices.Backward(slices.Clone(w.children)) {
		c.s.mapWindow(c, child)
	}

	return nil
}

func (c *client) UnmapWindow(q *proto.UnmapWindowRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	c.s.unmap(w, false)

	return nil
}

func (c *client) UnmapSubwindows(q *proto.UnmapSubwindowsRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	for _, child := range slices.Clone(w.children) {
		c.s.unmap(child, false)
	}

	return nil
}

func (w *window) place(at int) bool {
	p := w.parent
	from := w.index()

	p.children = slices.Delete(p.children, from, from+1)
	if at > from {
		at--
	}

	at = min(max(at, 0), len(p.children))
	p.children = slices.Insert(p.children, at, w)

	return at != from
}

func (w *window) restack(sibling *window, mode uint32) bool {
	siblings := w.parent.children
	top, bottom := len(siblings), 0
	at := w.index()

	occluded := func() bool {
		if sibling != nil {
			return sibling.index() > at && overlaps(sibling, w)
		}

		return slices.ContainsFunc(siblings[at+1:], func(o *window) bool { return overlaps(o, w) })
	}

	occluding := func() bool {
		if sibling != nil {
			return sibling.index() < at && overlaps(w, sibling)
		}

		return slices.ContainsFunc(siblings[:at], func(o *window) bool { return overlaps(w, o) })
	}

	switch mode {
	case proto.StackModeAbove:
		if sibling != nil {
			return w.place(sibling.index() + 1)
		}

		return w.place(top)
	case proto.StackModeBelow:
		if sibling != nil {
			return w.place(sibling.index())
		}

		return w.place(bottom)
	case proto.StackModeTopIf:
		if occluded() {
			return w.place(top)
		}
	case proto.StackModeBottomIf:
		if occluding() {
			return w.place(bottom)
		}
	case proto.StackModeOpposite:
		if occluded() {
			return w.place(top)
		}

		if occluding() {
			return w.place(bottom)
		}
	}

	return false
}

func (w *window) below() proto.Window {
	if i := w.index(); i > 0 {
		return w.parent.children[i-1].id
	}

	return proto.WindowNone
}

func (s *Server) resizeChildren(w *window, dx, dy, dw, dh int) {
	for _, child := range slices.Clone(w.children) {
		mx, my := 0, 0

		switch child.attr.winGravity {
		case proto.GravityWinUnmap:
			s.unmap(child, true)
			continue
		case proto.GravityNorth:
			mx = dw / 2
		case proto.GravityNorthEast:
			mx = dw
		case proto.GravityWest:
			my = dh / 2
		case proto.GravityCenter:
			mx, my = dw/2, dh/2
		case proto.GravityEast:
			mx, my = dw, dh/2
		case proto.GravitySouthWest:
			my = dh
		case proto.GravitySouth:
			mx, my = dw/2, dh
		case proto.GravitySouthEast:
			mx, my = dw, dh
		case proto.GravityStatic:
			mx, my = -dx, -dy
		}

		if mx == 0 && my == 0 {
			continue
		}

		child.x += int16(mx)
		child.y += int16(my)

		child.notify(func(event proto.Window) proto.Event {
			return &proto.GravityNotifyEvent{Event: event, Window: child.id, X: child.x, Y: child.y}
		})
	}
}

func (c *client) ConfigureWindow(q *proto.ConfigureWindowRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	mask := q.ValueMask

	if mask&^(proto.ConfigWindowStackMode<<1-1) != 0 {
		return bad(proto.BadValue, uint32(mask))
	}

	if w.class == proto.WindowClassInputOnly && mask&proto.ConfigWindowBorderWidth != 0 {
		return bad(proto.BadMatch, 0)
	}

	if mask&proto.ConfigWindowSibling != 0 && mask&proto.ConfigWindowStackMode == 0 {
		return bad(proto.BadMatch, 0)
	}

	if mask&proto.ConfigWindowWidth != 0 && uint16(q.Width) == 0 {
		return bad(proto.BadValue, 0)
	}

	if mask&proto.ConfigWindowHeight != 0 && uint16(q.Height) == 0 {
		return bad(proto.BadValue, 0)
	}

	if mask&proto.ConfigWindowStackMode != 0 && q.StackMode > proto.StackModeOpposite {
		return bad(proto.BadValue, q.StackMode)
	}

	var sibling *window

	if mask&proto.ConfigWindowSibling != 0 {
		if sibling, err = s.window(q.Sibling); err != nil {
			return err
		}

		if sibling == w || sibling.parent != w.parent {
			return bad(proto.BadMatch, 0)
		}
	}

	if w.parent == nil {
		return nil
	}

	x, y, width, height, border := w.x, w.y, w.width, w.height, w.border

	if mask&proto.ConfigWindowX != 0 {
		x = int16(q.X)
	}

	if mask&proto.ConfigWindowY != 0 {
		y = int16(q.Y)
	}

	if mask&proto.ConfigWindowWidth != 0 {
		width = uint16(q.Width)
	}

	if mask&proto.ConfigWindowHeight != 0 {
		height = uint16(q.Height)
	}

	if mask&proto.ConfigWindowBorderWidth != 0 {
		border = uint16(q.BorderWidth)
	}

	if !w.attr.overrideRedirect {
		if r := w.parent.selector(proto.EventMaskSubstructureRedirect); r != nil && r != c {
			ev := &proto.ConfigureRequestEvent{
				StackMode: proto.StackModeAbove, Parent: w.parent.id, Window: w.id,
				X: x, Y: y, Width: width, Height: height, BorderWidth: border, ValueMask: mask,
			}

			if mask&proto.ConfigWindowStackMode != 0 {
				ev.StackMode = uint8(q.StackMode)
			}

			if sibling != nil {
				ev.Sibling = sibling.id
			}

			r.send(ev)

			return nil
		}
	}

	if width != w.width || height != w.height {
		if r := w.selector(proto.EventMaskResizeRedirect); r != nil && r != c {
			r.send(&proto.ResizeRequestEvent{Window: w.id, Width: width, Height: height})
			width, height = w.width, w.height
			mask &^= proto.ConfigWindowWidth | proto.ConfigWindowHeight
		}
	}

	dx := int(x) + int(border) - int(w.x) - int(w.border)
	dy := int(y) + int(border) - int(w.y) - int(w.border)
	dw, dh := int(width)-int(w.width), int(height)-int(w.height)

	if (dw != 0 || dh != 0) && w.attr.bitGravity != proto.GravityNorthWest {
		w.discard = true
	}

	changed := x != w.x || y != w.y || width != w.width || height != w.height || border != w.border
	w.x, w.y, w.width, w.height, w.border = x, y, width, height, border

	restacked := false
	if mask&proto.ConfigWindowStackMode != 0 {
		restacked = w.restack(sibling, q.StackMode)
	}

	if !changed && !restacked {
		return nil
	}

	s.dirty = true

	w.notify(func(event proto.Window) proto.Event {
		return &proto.ConfigureNotifyEvent{
			Event: event, Window: w.id, AboveSibling: w.below(), X: w.x, Y: w.y, Width: w.width, Height: w.height,
			BorderWidth: w.border, OverrideRedirect: w.attr.overrideRedirect,
		}
	})

	s.presentConfigure(w)

	if dw != 0 || dh != 0 {
		s.resizeChildren(w, dx, dy, dw, dh)
	}

	return nil
}

func (c *client) CirculateWindow(q *proto.CirculateWindowRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	if q.Direction > proto.CirculateLowerHighest {
		return bad(proto.BadValue, uint32(q.Direction))
	}

	var target *window

	place := uint8(proto.PlaceOnTop)

	if q.Direction == proto.CirculateRaiseLowest {
		for i, child := range w.children {
			if slices.ContainsFunc(w.children[i+1:], func(o *window) bool { return overlaps(o, child) }) {
				target = child
				break
			}
		}
	} else {
		place = proto.PlaceOnBottom

		for i, child := range slices.Backward(w.children) {
			if slices.ContainsFunc(w.children[:i], func(o *window) bool { return overlaps(child, o) }) {
				target = child
				break
			}
		}
	}

	if target == nil {
		return nil
	}

	if r := w.selector(proto.EventMaskSubstructureRedirect); r != nil && r != c {
		r.send(&proto.CirculateRequestEvent{Event: w.id, Window: target.id, Place: place})
		return nil
	}

	c.s.dirty = true

	if place == proto.PlaceOnTop {
		target.place(len(w.children))
	} else {
		target.place(0)
	}

	target.notify(func(event proto.Window) proto.Event {
		return &proto.CirculateNotifyEvent{Event: event, Window: target.id, Place: place}
	})

	return nil
}

func (c *client) GetGeometry(q *proto.GetGeometryRequest) (*proto.GetGeometryReply, error) {
	cv, w, err := c.s.drawable(q.Drawable)
	if err != nil {
		return nil, err
	}

	if w == nil {
		return &proto.GetGeometryReply{Depth: cv.depth, Root: rootID, Width: uint16(cv.width), Height: uint16(cv.height)}, nil
	}

	return &proto.GetGeometryReply{Depth: w.depth, Root: rootID, X: w.x, Y: w.y, Width: w.width, Height: w.height, BorderWidth: w.border}, nil
}

func (c *client) QueryTree(q *proto.QueryTreeRequest) (*proto.QueryTreeReply, error) {
	w, err := c.s.window(q.Window)
	if err != nil {
		return nil, err
	}

	reply := &proto.QueryTreeReply{Root: rootID}
	if w.parent != nil {
		reply.Parent = w.parent.id
	}

	for _, child := range w.children {
		reply.Children = append(reply.Children, child.id)
	}

	return reply, nil
}

func (c *client) TranslateCoordinates(q *proto.TranslateCoordinatesRequest) (*proto.TranslateCoordinatesReply, error) {
	src, err := c.s.window(q.SrcWindow)
	if err != nil {
		return nil, err
	}

	dst, err := c.s.window(q.DstWindow)
	if err != nil {
		return nil, err
	}

	sx, sy := src.origin()
	dx, dy := dst.origin()
	x, y := sx+int(q.SrcX)-dx, sy+int(q.SrcY)-dy

	reply := &proto.TranslateCoordinatesReply{SameScreen: true, DstX: int16(x), DstY: int16(y)}
	if child := dst.childAt(x, y); child != nil {
		reply.Child = child.id
	}

	return reply, nil
}

func (c *client) QueryPointer(q *proto.QueryPointerRequest) (*proto.QueryPointerReply, error) {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return nil, err
	}

	ox, oy := w.origin()
	x, y := int(s.pointer.x)-ox, int(s.pointer.y)-oy

	s.in.hint = nil

	reply := &proto.QueryPointerReply{SameScreen: true, Root: rootID, RootX: s.pointer.x, RootY: s.pointer.y, WinX: int16(x), WinY: int16(y), Mask: s.state()}
	if child := w.childAt(x, y); child != nil {
		reply.Child = child.id
	}

	return reply, nil
}
