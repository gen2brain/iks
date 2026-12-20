package iks

import (
	"github.com/gen2brain/iks/internal/proto"
)

type glyphSet struct {
	depth  uint8
	glyphs map[uint32]*renderGlyph
	refs   int
}

const glyphCost = 16

type renderGlyph struct {
	canvas
	info proto.RenderGlyphinfo
}

func (g *renderGlyph) cost() int64 {
	return int64(len(g.pix)) + glyphCost
}

type placed struct {
	g    *renderGlyph
	x, y int
}

func (s *Server) glyphSet(id proto.RenderGlyphset) (*glyphSet, error) {
	if gs, ok := s.res[uint32(id)].(*glyphSet); ok {
		return gs, nil
	}

	return nil, bad(proto.RenderBadGlyphSet, uint32(id))
}

func (s *Server) unrefGlyphs(gs *glyphSet) {
	if gs.refs--; gs.refs > 0 {
		return
	}

	for _, g := range gs.glyphs {
		s.pixels -= g.cost()
	}

	gs.glyphs = nil
}

func (c *client) RenderCreateGlyphSet(q *proto.RenderCreateGlyphSetRequest) error {
	if err := c.fresh(uint32(q.Gsid)); err != nil {
		return err
	}

	depth, err := formatDepth(q.Format)
	if err != nil {
		return err
	}

	if depth == 24 {
		return bad(proto.BadMatch, 0)
	}

	c.s.res[uint32(q.Gsid)] = &glyphSet{depth: depth, glyphs: map[uint32]*renderGlyph{}, refs: 1}

	return nil
}

func (c *client) RenderReferenceGlyphSet(q *proto.RenderReferenceGlyphSetRequest) error {
	if err := c.fresh(uint32(q.Gsid)); err != nil {
		return err
	}

	gs, err := c.s.glyphSet(q.Existing)
	if err != nil {
		return err
	}

	gs.refs++
	c.s.res[uint32(q.Gsid)] = gs

	return nil
}

func (c *client) RenderFreeGlyphSet(q *proto.RenderFreeGlyphSetRequest) error {
	if _, err := c.s.glyphSet(q.Glyphset); err != nil {
		return err
	}

	c.s.drop(uint32(q.Glyphset))

	return nil
}

func (c *client) RenderAddGlyphs(q *proto.RenderAddGlyphsRequest) error {
	s := c.s

	gs, err := s.glyphSet(q.Glyphset)
	if err != nil {
		return err
	}

	if len(q.Glyphids) != len(q.Glyphs) {
		return proto.ErrLength
	}

	var (
		added []*renderGlyph
		total int64
	)

	for _, info := range q.Glyphs {
		total += int64(info.Width)*int64(info.Height) + glyphCost
	}

	if total > maxPixmapPixels || s.pixels+total > maxPixels {
		return bad(proto.BadAlloc, 0)
	}

	data := q.Data

	for _, info := range q.Glyphs {
		width, height := int(info.Width), int(info.Height)
		stride := width * 4

		switch gs.depth {
		case 1:
			stride = bitmapStride(width)
		case 4, 8:
			stride = pad(width)
		}

		if len(data) < stride*height {
			return proto.ErrLength
		}

		g := &renderGlyph{info: info, canvas: newCanvas(width, height, gs.depth)}

		for y := range height {
			line := data[y*stride:]

			for x := range width {
				switch gs.depth {
				case 1:
					g.pix[y*width+x] = uint32(line[x/8]>>(x%8)) & 1
				case 4, 8:
					g.pix[y*width+x] = uint32(line[x]) & depthMask(gs.depth)
				default:
					g.pix[y*width+x] = uint32(line[x*4]) | uint32(line[x*4+1])<<8 | uint32(line[x*4+2])<<16 | uint32(line[x*4+3])<<24
				}
			}
		}

		data = data[stride*height:]
		added = append(added, g)
	}

	for i, g := range added {
		if old := gs.glyphs[q.Glyphids[i]]; old != nil {
			s.pixels -= old.cost()
		}

		gs.glyphs[q.Glyphids[i]] = g
		s.pixels += g.cost()
	}

	return nil
}

func (c *client) RenderFreeGlyphs(q *proto.RenderFreeGlyphsRequest) error {
	s := c.s

	gs, err := s.glyphSet(q.Glyphset)
	if err != nil {
		return err
	}

	for _, id := range q.Glyphs {
		g := gs.glyphs[uint32(id)]
		if g == nil {
			return bad(proto.RenderBadGlyph, uint32(id))
		}

		s.pixels -= g.cost()
		delete(gs.glyphs, uint32(id))
	}

	return nil
}

func (c *client) glyphs(op uint8, srcID, dstID proto.RenderPicture, format proto.RenderPictformat, set proto.RenderGlyphset, sx, sy int16, cmds []uint8, size int) error {
	s := c.s

	src, err := s.picture(srcID)
	if err != nil {
		return err
	}

	dst, err := s.picture(dstID)
	if err != nil {
		return err
	}

	gs, err := s.glyphSet(set)
	if err != nil {
		return err
	}

	if !validOp(op) {
		return bad(proto.RenderBadPictOp, uint32(op))
	}

	if dst.cv == nil {
		return bad(proto.BadMatch, 0)
	}

	depth := uint8(0)

	if format != 0 {
		if depth, err = formatDepth(format); err != nil {
			return err
		}
	}

	var (
		list   []placed
		x, y   int
		rx, ry int
		first  = true
		box    rect
	)

	for len(cmds) >= 8 {
		n := int(cmds[0])
		dx, dy := int(int16(c.order.Uint16(cmds[4:]))), int(int16(c.order.Uint16(cmds[6:])))
		cmds = cmds[8:]

		if n == 255 {
			if len(cmds) < 4 {
				return proto.ErrLength
			}

			if gs, err = s.glyphSet(proto.RenderGlyphset(c.order.Uint32(cmds))); err != nil {
				return err
			}

			cmds = cmds[4:]

			continue
		}

		if len(cmds) < n*size {
			return proto.ErrLength
		}

		x, y = x+dx, y+dy

		if first {
			rx, ry, first = x, y, false
		}

		for i := range n {
			var id uint32

			switch size {
			case 1:
				id = uint32(cmds[i])
			case 2:
				id = uint32(c.order.Uint16(cmds[i*2:]))
			default:
				id = c.order.Uint32(cmds[i*4:])
			}

			g := gs.glyphs[id]
			if g == nil {
				return bad(proto.RenderBadGlyph, id)
			}

			at := placed{g, x - int(g.info.X), y - int(g.info.Y)}
			if g.width > 0 && g.height > 0 {
				r := rect{at.x, at.y, at.x + g.width, at.y + g.height}
				if box.empty() {
					box = r
				} else {
					box = rect{min(box.x0, r.x0), min(box.y0, r.y0), max(box.x1, r.x1), max(box.y1, r.y1)}
				}

				list = append(list, at)
			}

			x, y = x+int(g.info.XOff), y+int(g.info.YOff)
		}

		cmds = cmds[min(pad(n*size), len(cmds)):]
	}

	stamp := func(at placed) *picture {
		return &picture{cv: &at.g.canvas, depth: at.g.depth, component: at.g.depth == 32}
	}

	if depth == 0 {
		for _, at := range list {
			if err := s.composite(op, src, stamp(at), dst, int(sx)+at.x-rx, int(sy)+at.y-ry, 0, 0, at.x, at.y, at.g.width, at.g.height); err != nil {
				return err
			}
		}

		return nil
	}

	clip, ox, oy := dst.target()
	limit := clip.bounds()
	box = box.intersect(rect{limit.x0 - ox, limit.y0 - oy, limit.x1 - ox, limit.y1 - oy})

	if box.empty() {
		return nil
	}

	cv := newCanvas(box.x1-box.x0, box.y1-box.y0, depth)
	mask := &picture{cv: &cv, depth: depth, component: depth == 32}

	for _, at := range list {
		if err := s.composite(proto.RenderPictOpAdd, stamp(at), nil, mask, 0, 0, 0, 0, at.x-box.x0, at.y-box.y0, at.g.width, at.g.height); err != nil {
			return err
		}
	}

	return s.composite(op, src, mask, dst, int(sx)+box.x0-rx, int(sy)+box.y0-ry, 0, 0, box.x0, box.y0, cv.width, cv.height)
}

func (c *client) RenderCompositeGlyphs8(q *proto.RenderCompositeGlyphs8Request) error {
	return c.glyphs(q.Op, q.Src, q.Dst, q.MaskFormat, q.Glyphset, q.SrcX, q.SrcY, q.Glyphcmds, 1)
}

func (c *client) RenderCompositeGlyphs16(q *proto.RenderCompositeGlyphs16Request) error {
	return c.glyphs(q.Op, q.Src, q.Dst, q.MaskFormat, q.Glyphset, q.SrcX, q.SrcY, q.Glyphcmds, 2)
}

func (c *client) RenderCompositeGlyphs32(q *proto.RenderCompositeGlyphs32Request) error {
	return c.glyphs(q.Op, q.Src, q.Dst, q.MaskFormat, q.Glyphset, q.SrcX, q.SrcY, q.Glyphcmds, 4)
}
