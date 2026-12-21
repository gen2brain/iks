package iks

import (
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	maxPixmapSide   = 32767
	maxPixmapPixels = 1 << 26
	maxPixels       = 1 << 28
	maxWalls        = 1 << 22
)

type gc struct {
	id                proto.Gcontext
	depth             uint8
	function          uint8
	planeMask         uint32
	fg, bg            uint32
	lineWidth         uint16
	lineStyle         uint8
	capStyle          uint8
	joinStyle         uint8
	fillStyle         uint8
	fillRule          uint8
	tile              *pixmap
	stipple           *pixmap
	tsx, tsy          int
	font              *font
	subwindowMode     uint8
	graphicsExposures bool
	clipX, clipY      int
	clip              *region
	dashOffset        uint16
	dashes            []uint8
	arcMode           uint8
}

func (s *Server) gc(id proto.Gcontext) (*gc, error) {
	if g, ok := s.res[uint32(id)].(*gc); ok {
		return g, nil
	}

	return nil, bad(proto.BadGContext, uint32(id))
}

func (s *Server) pixmap(id proto.Pixmap) (*pixmap, error) {
	if p, ok := s.res[uint32(id)].(*pixmap); ok {
		return p, nil
	}

	return nil, bad(proto.BadPixmap, uint32(id))
}

func (s *Server) drawable(id proto.Drawable) (*canvas, *window, error) {
	switch d := s.res[uint32(id)].(type) {
	case *window:
		return s.canvas(d), d, nil
	case *pixmap:
		return &d.canvas, nil, nil
	}

	return nil, nil, bad(proto.BadDrawable, uint32(id))
}

func bitmapRegion(p *pixmap) (region, error) {
	var out region

	total := 0

	for y := range p.height {
		var walls []int

		row := p.pix[y*p.width : (y+1)*p.width]
		on := false

		for x, v := range row {
			if (v&1 != 0) != on {
				walls = append(walls, x)
				on = !on
			}
		}

		if on {
			walls = append(walls, p.width)
		}

		if total += len(walls); total > maxWalls {
			return region{}, bad(proto.BadAlloc, 0)
		}

		out.addRow(y, walls)
	}

	return out, nil
}

func (s *Server) setGC(g *gc, q *proto.ChangeGCRequest) error {
	mask := q.ValueMask

	if mask&^(proto.GCArcMode<<1-1) != 0 {
		return bad(proto.BadValue, mask)
	}

	limit := func(bit uint32, value, top uint32) error {
		if mask&bit != 0 && value > top {
			return bad(proto.BadValue, value)
		}

		return nil
	}

	checks := []error{
		limit(proto.GCFunction, q.Function, proto.GXSet),
		limit(proto.GCLineWidth, q.LineWidth, 0xffff),
		limit(proto.GCLineStyle, q.LineStyle, proto.LineStyleDoubleDash),
		limit(proto.GCCapStyle, q.CapStyle, proto.CapStyleProjecting),
		limit(proto.GCJoinStyle, q.JoinStyle, proto.JoinStyleBevel),
		limit(proto.GCFillStyle, q.FillStyle, proto.FillStyleOpaqueStippled),
		limit(proto.GCFillRule, q.FillRule, proto.FillRuleWinding),
		limit(proto.GCSubwindowMode, q.SubwindowMode, proto.SubwindowModeIncludeInferiors),
		limit(proto.GCGraphicsExposures, uint32(q.GraphicsExposures), 1),
		limit(proto.GCDashOffset, q.DashOffset, 0xffff),
		limit(proto.GCArcMode, q.ArcMode, proto.ArcModePieSlice),
	}

	for _, err := range checks {
		if err != nil {
			return err
		}
	}

	if mask&proto.GCDashList != 0 && (q.Dashes == 0 || q.Dashes > 255) {
		return bad(proto.BadValue, q.Dashes)
	}

	var tile, stipple, clipMask *pixmap

	var clipRegion region

	var err error

	if mask&proto.GCTile != 0 {
		if tile, err = s.pixmap(q.Tile); err != nil {
			return err
		}

		if tile.depth != g.depth {
			return bad(proto.BadMatch, 0)
		}
	}

	if mask&proto.GCStipple != 0 {
		if stipple, err = s.pixmap(q.Stipple); err != nil {
			return err
		}

		if stipple.depth != 1 {
			return bad(proto.BadMatch, 0)
		}
	}

	if mask&proto.GCClipMask != 0 && q.ClipMask != proto.PixmapNone {
		if clipMask, err = s.pixmap(q.ClipMask); err != nil {
			return err
		}

		if clipMask.depth != 1 {
			return bad(proto.BadMatch, 0)
		}

		if clipRegion, err = bitmapRegion(clipMask); err != nil {
			return err
		}
	}

	var fnt *font

	if mask&proto.GCFont != 0 {
		if fnt, err = s.font(q.Font); err != nil {
			return err
		}
	}

	if mask&proto.GCFunction != 0 {
		g.function = uint8(q.Function)
	}

	if mask&proto.GCPlaneMask != 0 {
		g.planeMask = q.PlaneMask
	}

	if mask&proto.GCForeground != 0 {
		g.fg = q.Foreground
	}

	if mask&proto.GCBackground != 0 {
		g.bg = q.Background
	}

	if mask&proto.GCLineWidth != 0 {
		g.lineWidth = uint16(q.LineWidth)
	}

	if mask&proto.GCLineStyle != 0 {
		g.lineStyle = uint8(q.LineStyle)
	}

	if mask&proto.GCCapStyle != 0 {
		g.capStyle = uint8(q.CapStyle)
	}

	if mask&proto.GCJoinStyle != 0 {
		g.joinStyle = uint8(q.JoinStyle)
	}

	if mask&proto.GCFillStyle != 0 {
		g.fillStyle = uint8(q.FillStyle)
	}

	if mask&proto.GCFillRule != 0 {
		g.fillRule = uint8(q.FillRule)
	}

	if mask&proto.GCTile != 0 {
		s.hold(&g.tile, tile)
	}

	if mask&proto.GCStipple != 0 {
		s.hold(&g.stipple, stipple)
	}

	if mask&proto.GCTileStippleOriginX != 0 {
		g.tsx = int(int16(q.TileStippleXOrigin))
	}

	if mask&proto.GCTileStippleOriginY != 0 {
		g.tsy = int(int16(q.TileStippleYOrigin))
	}

	if mask&proto.GCFont != 0 {
		g.font = fnt
	}

	if mask&proto.GCSubwindowMode != 0 {
		g.subwindowMode = uint8(q.SubwindowMode)
	}

	if mask&proto.GCGraphicsExposures != 0 {
		g.graphicsExposures = q.GraphicsExposures != 0
	}

	if mask&proto.GCClipOriginX != 0 {
		g.clipX = int(int16(q.ClipXOrigin))
	}

	if mask&proto.GCClipOriginY != 0 {
		g.clipY = int(int16(q.ClipYOrigin))
	}

	if mask&proto.GCClipMask != 0 {
		g.clip = nil

		if clipMask != nil {
			g.clip = &clipRegion
		}
	}

	if mask&proto.GCDashOffset != 0 {
		g.dashOffset = uint16(q.DashOffset)
	}

	if mask&proto.GCDashList != 0 {
		g.dashes = []uint8{uint8(q.Dashes), uint8(q.Dashes)}
	}

	if mask&proto.GCArcMode != 0 {
		g.arcMode = uint8(q.ArcMode)
	}

	return nil
}

func (c *client) CreateGC(q *proto.CreateGCRequest) error {
	s := c.s

	if err := c.fresh(uint32(q.Cid)); err != nil {
		return err
	}

	cv, w, err := s.drawable(q.Drawable)
	if err != nil {
		return err
	}

	depth := cv.depth
	if w != nil {
		if w.class == proto.WindowClassInputOnly {
			return bad(proto.BadMatch, 0)
		}

		depth = w.depth
	}

	g := &gc{
		id:                q.Cid,
		depth:             depth,
		function:          proto.GXCopy,
		planeMask:         ^uint32(0),
		bg:                1,
		capStyle:          proto.CapStyleButt,
		arcMode:           proto.ArcModePieSlice,
		graphicsExposures: true,
		dashes:            []uint8{4, 4},
	}

	err = s.setGC(g, &proto.ChangeGCRequest{
		Gc: q.Cid, ValueMask: q.ValueMask, Function: q.Function, PlaneMask: q.PlaneMask, Foreground: q.Foreground,
		Background: q.Background, LineWidth: q.LineWidth, LineStyle: q.LineStyle, CapStyle: q.CapStyle, JoinStyle: q.JoinStyle,
		FillStyle: q.FillStyle, FillRule: q.FillRule, Tile: q.Tile, Stipple: q.Stipple, TileStippleXOrigin: q.TileStippleXOrigin,
		TileStippleYOrigin: q.TileStippleYOrigin, Font: q.Font, SubwindowMode: q.SubwindowMode, GraphicsExposures: q.GraphicsExposures,
		ClipXOrigin: q.ClipXOrigin, ClipYOrigin: q.ClipYOrigin, ClipMask: q.ClipMask, DashOffset: q.DashOffset, Dashes: q.Dashes,
		ArcMode: q.ArcMode,
	})
	if err != nil {
		return err
	}

	s.res[uint32(g.id)] = g

	return nil
}

func (c *client) ChangeGC(q *proto.ChangeGCRequest) error {
	g, err := c.s.gc(q.Gc)
	if err != nil {
		return err
	}

	return c.s.setGC(g, q)
}

func (c *client) CopyGC(q *proto.CopyGCRequest) error {
	src, err := c.s.gc(q.SrcGc)
	if err != nil {
		return err
	}

	dst, err := c.s.gc(q.DstGc)
	if err != nil {
		return err
	}

	if src.depth != dst.depth {
		return bad(proto.BadMatch, 0)
	}

	if q.ValueMask&^(proto.GCArcMode<<1-1) != 0 {
		return bad(proto.BadValue, q.ValueMask)
	}

	mask := q.ValueMask

	if mask&proto.GCFunction != 0 {
		dst.function = src.function
	}

	if mask&proto.GCPlaneMask != 0 {
		dst.planeMask = src.planeMask
	}

	if mask&proto.GCForeground != 0 {
		dst.fg = src.fg
	}

	if mask&proto.GCBackground != 0 {
		dst.bg = src.bg
	}

	if mask&proto.GCLineWidth != 0 {
		dst.lineWidth = src.lineWidth
	}

	if mask&proto.GCLineStyle != 0 {
		dst.lineStyle = src.lineStyle
	}

	if mask&proto.GCCapStyle != 0 {
		dst.capStyle = src.capStyle
	}

	if mask&proto.GCJoinStyle != 0 {
		dst.joinStyle = src.joinStyle
	}

	if mask&proto.GCFillStyle != 0 {
		dst.fillStyle = src.fillStyle
	}

	if mask&proto.GCFillRule != 0 {
		dst.fillRule = src.fillRule
	}

	if mask&proto.GCTile != 0 {
		c.s.hold(&dst.tile, src.tile)
	}

	if mask&proto.GCStipple != 0 {
		c.s.hold(&dst.stipple, src.stipple)
	}

	if mask&proto.GCTileStippleOriginX != 0 {
		dst.tsx = src.tsx
	}

	if mask&proto.GCTileStippleOriginY != 0 {
		dst.tsy = src.tsy
	}

	if mask&proto.GCFont != 0 {
		dst.font = src.font
	}

	if mask&proto.GCSubwindowMode != 0 {
		dst.subwindowMode = src.subwindowMode
	}

	if mask&proto.GCGraphicsExposures != 0 {
		dst.graphicsExposures = src.graphicsExposures
	}

	if mask&proto.GCClipOriginX != 0 {
		dst.clipX = src.clipX
	}

	if mask&proto.GCClipOriginY != 0 {
		dst.clipY = src.clipY
	}

	if mask&proto.GCClipMask != 0 {
		dst.clip = src.clip
	}

	if mask&proto.GCDashOffset != 0 {
		dst.dashOffset = src.dashOffset
	}

	if mask&proto.GCDashList != 0 {
		dst.dashes = slices.Clone(src.dashes)
	}

	if mask&proto.GCArcMode != 0 {
		dst.arcMode = src.arcMode
	}

	return nil
}

func (c *client) SetDashes(q *proto.SetDashesRequest) error {
	g, err := c.s.gc(q.Gc)
	if err != nil {
		return err
	}

	if len(q.Dashes) == 0 || slices.Contains(q.Dashes, 0) {
		return bad(proto.BadValue, 0)
	}

	g.dashOffset = q.DashOffset
	g.dashes = slices.Clone(q.Dashes)

	if len(g.dashes)%2 == 1 {
		g.dashes = append(g.dashes, g.dashes...)
	}

	return nil
}

func (c *client) SetClipRectangles(q *proto.SetClipRectanglesRequest) error {
	g, err := c.s.gc(q.Gc)
	if err != nil {
		return err
	}

	if q.Ordering > proto.ClipOrderingYXBanded {
		return bad(proto.BadValue, uint32(q.Ordering))
	}

	r := wireRects(q.Rectangles, 0, 0)
	g.clip = &r
	g.clipX, g.clipY = int(q.ClipXOrigin), int(q.ClipYOrigin)

	return nil
}

func (c *client) FreeGC(q *proto.FreeGCRequest) error {
	if _, err := c.s.gc(q.Gc); err != nil {
		return err
	}

	c.s.drop(uint32(q.Gc))

	return nil
}

func (c *client) CreatePixmap(q *proto.CreatePixmapRequest) error {
	s := c.s

	if err := c.fresh(uint32(q.Pid)); err != nil {
		return err
	}

	if _, _, err := s.drawable(q.Drawable); err != nil {
		return err
	}

	if q.Width == 0 || q.Height == 0 {
		return bad(proto.BadValue, 0)
	}

	if !slices.Contains(pixmapDepths, q.Depth) {
		return bad(proto.BadValue, uint32(q.Depth))
	}

	size := int64(q.Width) * int64(q.Height)
	if q.Width > maxPixmapSide || q.Height > maxPixmapSide || size > maxPixmapPixels || s.pixels+size > maxPixels {
		return bad(proto.BadAlloc, 0)
	}

	s.pixels += size
	s.res[uint32(q.Pid)] = &pixmap{id: q.Pid, refs: 1, canvas: newCanvas(int(q.Width), int(q.Height), q.Depth)}

	return nil
}

func (c *client) FreePixmap(q *proto.FreePixmapRequest) error {
	if _, err := c.s.pixmap(q.Pixmap); err != nil {
		return err
	}

	c.s.drop(uint32(q.Pixmap))

	return nil
}

var pixmapDepths = []uint8{1, 4, 8, 24, 32}

func (s *Server) hold(dst **pixmap, p *pixmap) {
	if p != nil {
		p.refs++
	}

	if *dst != nil {
		s.unref(*dst)
	}

	*dst = p
}

func (s *Server) unref(p *pixmap) {
	if p.refs--; p.refs == 0 {
		s.pixels -= int64(len(p.pix))
	}
}

func (s *Server) drop(id uint32) {
	switch r := s.res[id].(type) {
	case *pixmap:
		s.unref(r)
	case *gc:
		s.hold(&r.tile, nil)
		s.hold(&r.stipple, nil)
	case *picture:
		s.freePicture(r)
	case *glyphSet:
		s.unrefGlyphs(r)
	case *syncCounter:
		s.destroyCounter(r)
	case *syncAlarm:
		s.destroyAlarm(r)
	case *syncFence:
		s.destroyFence(r)
	case *damage:
		s.destroyDamage(r)
	case *presentEvent:
		s.destroyPresentEvent(r)
	}

	delete(s.res, id)
}

func (s *Server) painter(drawable proto.Drawable, id proto.Gcontext) (*painter, *gc, error) {
	cv, w, err := s.drawable(drawable)
	if err != nil {
		return nil, nil, err
	}

	g, err := s.gc(id)
	if err != nil {
		return nil, nil, err
	}

	depth := cv.depth
	if w != nil {
		if w.class == proto.WindowClassInputOnly {
			return nil, nil, bad(proto.BadMatch, 0)
		}

		depth = w.depth
	}

	if depth != g.depth {
		return nil, nil, bad(proto.BadMatch, 0)
	}

	p := &painter{
		meter: s, s: s,
		dst: cv, function: g.function, planes: g.planeMask & depthMask(depth), depth: depth, style: g.fillStyle,
		fg: g.fg, bg: g.bg, tile: g.tile, stipple: g.stipple, win: w,
	}

	if w != nil {
		p.ox, p.oy = w.ox, w.oy
		p.clip = w.vis

		if g.subwindowMode == proto.SubwindowModeIncludeInferiors {
			p.clip = w.inner
		}
	} else {
		p.clip = rectRegion(cv.bounds())
	}

	p.tx, p.ty = p.ox+g.tsx, p.oy+g.tsy
	p.base = p.clip

	if g.clip != nil {
		p.clip = p.clip.intersect(g.clip.translate(p.ox+g.clipX, p.oy+g.clipY))
	}

	return p, g, nil
}
