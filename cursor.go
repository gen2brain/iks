package iks

import (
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
}

func (cu *cursor) image() []uint32 {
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

	if src.depth != 1 || int(q.X) >= src.width || int(q.Y) >= src.height {
		return bad(proto.BadMatch, 0)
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

	left := int(min(sg.info.LeftSideBearing, mg.info.LeftSideBearing))
	right := int(max(sg.info.RightSideBearing, mg.info.RightSideBearing))
	ascent := int(max(sg.info.Ascent, mg.info.Ascent))
	descent := int(max(sg.info.Descent, mg.info.Descent))

	cu := &cursor{
		id: q.Cid, width: right - left, height: ascent + descent, hotX: -left, hotY: ascent,
		fg: rgb8(q.ForeRed, q.ForeGreen, q.ForeBlue), bg: rgb8(q.BackRed, q.BackGreen, q.BackBlue),
	}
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

	if q.MaskFont != proto.FontNone {
		put(cu.mask, mg)
	} else {
		for i := range cu.mask {
			cu.mask[i] = true
		}
	}

	s.res[uint32(cu.id)] = cu

	return nil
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

	return nil
}
