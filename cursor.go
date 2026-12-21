package iks

import (
	"slices"
	"time"

	"github.com/gen2brain/iks/internal/proto"
)

type cursor struct {
	id     proto.Cursor
	width  int
	height int
	hotX   int
	hotY   int
	source []bool
	mask   []bool
	fg, bg uint32
	argb   []uint32
	shape  *CursorImage
	name   proto.Atom
	serial uint32
	frames []cursorFrame
}

type cursorFrame struct {
	cu    *cursor
	delay time.Duration
}

type cursorAnim struct {
	frame int
	turn  int
	timer *time.Timer
}

const minCursorDelay = 10 * time.Millisecond

func (s *Server) displayed() *cursor {
	cu := s.currentCursor()
	if len(cu.frames) == 0 {
		return cu
	}

	if cu != s.shown {
		return cu.frames[0].cu
	}

	return cu.frames[s.anim.frame%len(cu.frames)].cu
}

func (s *Server) animate(cu *cursor) {
	an := &s.anim
	an.frame = 0
	an.turn++

	if an.timer != nil {
		an.timer.Stop()
		an.timer = nil
	}

	if cu != nil && len(cu.frames) > 1 {
		s.nextFrame(cu, an.turn)
	}
}

func (s *Server) nextFrame(cu *cursor, turn int) {
	an := &s.anim

	an.timer = time.AfterFunc(max(cu.frames[an.frame].delay, minCursorDelay), func() {
		s.locked("cursor animation", func() {
			if s.closed || an.turn != turn || s.shown != cu {
				return
			}

			an.frame = (an.frame + 1) % len(cu.frames)
			s.signal()
			s.nextFrame(cu, turn)
		})
	})
}

const maxCursorSide = 1024

func (cu *cursor) image() []uint32 {
	if cu.argb != nil {
		return slices.Clone(cu.argb)
	}

	pix := make([]uint32, cu.width*cu.height)

	for i := range pix {
		switch {
		case !cu.mask[i]:
		case cu.source[i]:
			pix[i] = 0xff000000 | cu.fg
		default:
			pix[i] = 0xff000000 | cu.bg
		}
	}

	return pix
}

func rgb8(r, g, b uint16) uint32 {
	return uint32(r>>8)<<16 | uint32(g>>8)<<8 | uint32(b>>8)
}

func (s *Server) cursor(id proto.Cursor) (*cursor, error) {
	if cu, ok := s.res[uint32(id)].(*cursor); ok {
		return cu, nil
	}

	return nil, bad(proto.BadCursor, uint32(id))
}

func (c *client) CreateCursor(q *proto.CreateCursorRequest) error {
	s := c.s

	if err := c.fresh(uint32(q.Cid)); err != nil {
		return err
	}

	src, err := s.pixmap(q.Source)
	if err != nil {
		return err
	}

	var mask *pixmap

	if q.Mask != proto.PixmapNone {
		if mask, err = s.pixmap(q.Mask); err != nil {
			return err
		}

		if mask.depth != 1 || mask.width != src.width || mask.height != src.height {
			return bad(proto.BadMatch, 0)
		}
	}

	if src.depth != 1 || int(q.X) > src.width || int(q.Y) > src.height {
		return bad(proto.BadMatch, 0)
	}

	if src.width > maxCursorSide || src.height > maxCursorSide {
		return bad(proto.BadAlloc, 0)
	}

	cu := &cursor{
		id: q.Cid, width: src.width, height: src.height, hotX: int(q.X), hotY: int(q.Y),
		source: make([]bool, len(src.pix)), mask: make([]bool, len(src.pix)),
		fg: rgb8(q.ForeRed, q.ForeGreen, q.ForeBlue), bg: rgb8(q.BackRed, q.BackGreen, q.BackBlue),
	}

	for i, v := range src.pix {
		cu.source[i] = v&1 != 0
		cu.mask[i] = mask == nil || mask.pix[i]&1 != 0
	}

	s.res[uint32(cu.id)] = cu

	return nil
}

func (c *client) CreateGlyphCursor(q *proto.CreateGlyphCursorRequest) error {
	s := c.s

	if err := c.fresh(uint32(q.Cid)); err != nil {
		return err
	}

	sf, err := s.font(q.SourceFont)
	if err != nil {
		return err
	}

	sg := sf.face.glyphs[q.SourceChar]
	if sg == nil || q.SourceChar > sf.last {
		return bad(proto.BadValue, uint32(q.SourceChar))
	}

	mg := sg

	if q.MaskFont != proto.FontNone {
		mf, err := s.font(q.MaskFont)
		if err != nil {
			return err
		}

		if mg = mf.face.glyphs[q.MaskChar]; mg == nil || q.MaskChar > mf.last {
			return bad(proto.BadValue, uint32(q.MaskChar))
		}
	}

	if q.MaskFont == proto.FontNone {
		mg = nil
	}

	cu := glyphCursor(sg, mg)
	cu.id = q.Cid
	cu.fg, cu.bg = rgb8(q.ForeRed, q.ForeGreen, q.ForeBlue), rgb8(q.BackRed, q.BackGreen, q.BackBlue)
	s.res[uint32(cu.id)] = cu

	return nil
}

func glyphCursor(sg, mg *glyph) *cursor {
	box := sg
	if mg != nil {
		box = mg
	}

	left := int(min(sg.info.LeftSideBearing, box.info.LeftSideBearing))
	right := int(max(sg.info.RightSideBearing, box.info.RightSideBearing))
	ascent := int(max(sg.info.Ascent, box.info.Ascent))
	descent := int(max(sg.info.Descent, box.info.Descent))

	cu := &cursor{width: right - left, height: ascent + descent, hotX: -left, hotY: ascent}
	cu.source, cu.mask = make([]bool, cu.width*cu.height), make([]bool, cu.width*cu.height)

	put := func(dst []bool, g *glyph) {
		ox, oy := int(g.info.LeftSideBearing)-left, ascent-int(g.info.Ascent)

		for y := range g.height {
			for x := range g.width {
				dst[(oy+y)*cu.width+ox+x] = g.bits[y*g.width+x]
			}
		}
	}

	put(cu.source, sg)

	if mg != nil {
		put(cu.mask, mg)
	} else {
		for i := range cu.mask {
			cu.mask[i] = true
		}
	}

	return cu
}

func (c *client) FreeCursor(q *proto.FreeCursorRequest) error {
	if _, err := c.s.cursor(q.Cursor); err != nil {
		return err
	}

	delete(c.s.res, uint32(q.Cursor))

	return nil
}

func (c *client) RecolorCursor(q *proto.RecolorCursorRequest) error {
	cu, err := c.s.cursor(q.Cursor)
	if err != nil {
		return err
	}

	cu.fg, cu.bg = rgb8(q.ForeRed, q.ForeGreen, q.ForeBlue), rgb8(q.BackRed, q.BackGreen, q.BackBlue)
	cu.shape = nil

	if c.s.shown == cu {
		c.s.shown = nil
	}

	return nil
}

type CursorImage struct {
	Pix    []uint32
	Width  int
	Height int
	HotX   int
	HotY   int
}

const (
	defaultCursorGlyph = 68
	defaultCursorMask  = 69
)

func (s *Server) currentCursor() *cursor {
	if g := s.in.pointerGrab; g != nil && g.cursor != nil {
		return g.cursor
	}

	w := s.in.window
	if g := s.in.pointerGrab; g != nil && !w.inferior(g.window) {
		w = g.window
	}

	for ; w != nil; w = w.parent {
		if w.xiCursor != nil {
			return w.xiCursor
		}

		if w.attr.cursor != nil {
			return w.attr.cursor
		}
	}

	if s.arrow == nil {
		s.arrow = &cursor{width: 1, height: 1, source: []bool{true}, mask: []bool{true}}

		if fc, err := parseBDF("cursor"); err == nil && fc.glyphs[defaultCursorGlyph] != nil && fc.glyphs[defaultCursorMask] != nil {
			s.arrow = glyphCursor(fc.glyphs[defaultCursorGlyph], fc.glyphs[defaultCursorMask])
		}

		s.arrow.bg = 0xffffff
	}

	return s.arrow
}

func (s *Server) refreshCursor() {
	if cu := s.currentCursor(); cu != s.shown {
		s.shown = cu
		s.animate(cu)
		s.cursorNotify(cu)
		s.signal()
	}
}

func (s *Server) Cursor() *CursorImage {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.hides) > 0 {
		return hiddenCursor
	}

	cu := s.displayed()
	if cu.shape == nil {
		cu.shape = &CursorImage{Pix: cu.image(), Width: cu.width, Height: cu.height, HotX: cu.hotX, HotY: cu.hotY}
	}

	return cu.shape
}
