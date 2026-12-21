package iks

import (
	"math"
	"slices"
	"time"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	formatARGB32 proto.RenderPictformat = 0x30 + iota
	formatRGB24
	formatA8
	formatA4
	formatA1
)

var pictFormats = []proto.RenderPictforminfo{
	{Id: formatARGB32, Type: proto.RenderPictTypeDirect, Depth: 32, Direct: proto.RenderDirectformat{
		RedShift: 16, RedMask: 0xff, GreenShift: 8, GreenMask: 0xff, BlueMask: 0xff, AlphaShift: 24, AlphaMask: 0xff,
	}},
	{Id: formatRGB24, Type: proto.RenderPictTypeDirect, Depth: 24, Direct: proto.RenderDirectformat{
		RedShift: 16, RedMask: 0xff, GreenShift: 8, GreenMask: 0xff, BlueMask: 0xff,
	}},
	{Id: formatA8, Type: proto.RenderPictTypeDirect, Depth: 8, Direct: proto.RenderDirectformat{AlphaMask: 0xff}},
	{Id: formatA4, Type: proto.RenderPictTypeDirect, Depth: 4, Direct: proto.RenderDirectformat{AlphaMask: 0xf}},
	{Id: formatA1, Type: proto.RenderPictTypeDirect, Depth: 1, Direct: proto.RenderDirectformat{AlphaMask: 1}},
}

var filters = []struct {
	name     string
	alias    uint16
	bilinear bool
}{
	{"nearest", 0xffff, false},
	{"bilinear", 0xffff, true},
	{"fast", 0, false},
	{"good", 1, true},
	{"best", 1, true},
}

type picture struct {
	id         proto.RenderPicture
	cv         *canvas
	pm         *pixmap
	win        *window
	depth      uint8
	repeat     uint8
	clip       *region
	clipX      int
	clipY      int
	subwindows uint8
	sharp      bool
	component  bool
	bilinear   bool
	matrix     *[9]float64
	color      uint32
	shade      func(x, y float64) uint32
}

type gradient struct {
	pic    *picture
	stops  []float64
	colors [][4]float64
}

func formatDepth(id proto.RenderPictformat) (uint8, error) {
	for _, f := range pictFormats {
		if f.Id == id {
			return f.Depth, nil
		}
	}

	return 0, bad(proto.RenderBadPictFormat, uint32(id))
}

func (s *Server) picture(id proto.RenderPicture) (*picture, error) {
	if p, ok := s.res[uint32(id)].(*picture); ok {
		if p.win != nil {
			p.cv = s.canvas(p.win)
		}

		return p, nil
	}

	return nil, bad(proto.RenderBadPicture, uint32(id))
}

func (s *Server) freePicture(pic *picture) {
	if pic.pm != nil {
		s.unref(pic.pm)
	}

	if w := pic.win; w != nil {
		w.pictures = slices.DeleteFunc(w.pictures, func(o *picture) bool { return o == pic })
	}
}

func premultiplied(c proto.RenderColor) uint32 {
	return uint32(c.Alpha>>8)<<24 | uint32(c.Red>>8)<<16 | uint32(c.Green>>8)<<8 | uint32(c.Blue>>8)
}

func fixed(v proto.RenderFixed) float64 { return float64(v) / 65536 }

func (c *client) RenderQueryVersion(q *proto.RenderQueryVersionRequest) (*proto.RenderQueryVersionReply, error) {
	return &proto.RenderQueryVersionReply{MajorVersion: 0, MinorVersion: 11}, nil
}

func (c *client) RenderQueryPictFormats(q *proto.RenderQueryPictFormatsRequest) (*proto.RenderQueryPictFormatsReply, error) {
	return &proto.RenderQueryPictFormatsReply{
		NumDepths:  5,
		NumVisuals: 2,
		Formats:    pictFormats,
		Screens: []proto.RenderPictscreen{{Fallback: formatRGB24, Depths: []proto.RenderPictdepth{
			{Depth: 24, Visuals: []proto.RenderPictvisual{{Visual: visualID, Format: formatRGB24}}},
			{Depth: 1},
			{Depth: 4},
			{Depth: 8},
			{Depth: 32, Visuals: []proto.RenderPictvisual{{Visual: argbVisual, Format: formatARGB32}}},
		}}},
		Subpixels: []uint32{proto.RenderSubPixelUnknown},
	}, nil
}

func (c *client) RenderQueryPictIndexValues(q *proto.RenderQueryPictIndexValuesRequest) (*proto.RenderQueryPictIndexValuesReply, error) {
	if _, err := formatDepth(q.Format); err != nil {
		return nil, err
	}

	return nil, bad(proto.BadMatch, 0)
}

func (s *Server) changePicture(pic *picture, q *proto.RenderChangePictureRequest) error {
	if q.ValueMask&^(proto.RenderCPComponentAlpha<<1-1) != 0 {
		return bad(proto.BadValue, q.ValueMask)
	}

	has := func(bit uint32) bool { return q.ValueMask&bit != 0 }

	for _, v := range []struct {
		bit   uint32
		value uint32
		limit uint32
	}{
		{proto.RenderCPRepeat, q.Repeat, proto.RenderRepeatReflect},
		{proto.RenderCPGraphicsExposure, q.Graphicsexposure, 1},
		{proto.RenderCPSubwindowMode, q.Subwindowmode, proto.SubwindowModeIncludeInferiors},
		{proto.RenderCPPolyEdge, q.Polyedge, proto.RenderPolyEdgeSmooth},
		{proto.RenderCPPolyMode, q.Polymode, proto.RenderPolyModeImprecise},
		{proto.RenderCPComponentAlpha, q.Componentalpha, 1},
	} {
		if has(v.bit) && v.value > v.limit {
			return bad(proto.BadValue, v.value)
		}
	}

	if has(proto.RenderCPAlphaMap) && q.Alphamap != proto.RenderPictureNone {
		if _, err := s.picture(q.Alphamap); err != nil {
			return err
		}

		return bad(proto.BadImplementation, 0)
	}

	if has(proto.RenderCPClipMask) {
		if q.Clipmask == proto.PixmapNone {
			pic.clip = nil
		} else {
			pm, err := s.pixmap(q.Clipmask)
			if err != nil {
				return err
			}

			if pm.depth != 1 {
				return bad(proto.BadMatch, 0)
			}

			r, err := bitmapRegion(pm)
			if err != nil {
				return err
			}

			pic.clip = &r
		}
	}

	if has(proto.RenderCPRepeat) {
		pic.repeat = uint8(q.Repeat)
	}

	if has(proto.RenderCPClipXOrigin) {
		pic.clipX = int(q.Clipxorigin)
	}

	if has(proto.RenderCPClipYOrigin) {
		pic.clipY = int(q.Clipyorigin)
	}

	if has(proto.RenderCPSubwindowMode) {
		pic.subwindows = uint8(q.Subwindowmode)
	}

	if has(proto.RenderCPPolyEdge) {
		pic.sharp = q.Polyedge == proto.RenderPolyEdgeSharp
	}

	if has(proto.RenderCPComponentAlpha) {
		pic.component = q.Componentalpha != 0
	}

	return nil
}

func (c *client) RenderCreatePicture(q *proto.RenderCreatePictureRequest) error {
	s := c.s

	if err := c.fresh(uint32(q.Pid)); err != nil {
		return err
	}

	pic := &picture{id: q.Pid}
	have := uint8(0)

	switch d := s.res[uint32(q.Drawable)].(type) {
	case *window:
		if d.class == proto.WindowClassInputOnly {
			return bad(proto.BadMatch, 0)
		}

		pic.cv, pic.win, have = s.canvas(d), d, d.depth
	case *pixmap:
		pic.cv, pic.pm, have = &d.canvas, d, d.depth
	default:
		return bad(proto.BadDrawable, uint32(q.Drawable))
	}

	depth, err := formatDepth(q.Format)
	if err != nil {
		return err
	}

	if depth != have {
		return bad(proto.BadMatch, 0)
	}

	pic.depth = depth

	err = s.changePicture(pic, &proto.RenderChangePictureRequest{
		ValueMask: q.ValueMask, Repeat: q.Repeat, Alphamap: q.Alphamap, Alphaxorigin: q.Alphaxorigin, Alphayorigin: q.Alphayorigin,
		Clipxorigin: q.Clipxorigin, Clipyorigin: q.Clipyorigin, Clipmask: q.Clipmask, Graphicsexposure: q.Graphicsexposure,
		Subwindowmode: q.Subwindowmode, Polyedge: q.Polyedge, Polymode: q.Polymode, Dither: q.Dither, Componentalpha: q.Componentalpha,
	})
	if err != nil {
		return err
	}

	if pic.pm != nil {
		pic.pm.refs++
	} else {
		pic.win.pictures = append(pic.win.pictures, pic)
	}

	s.res[uint32(pic.id)] = pic

	return nil
}

func (c *client) RenderChangePicture(q *proto.RenderChangePictureRequest) error {
	pic, err := c.s.picture(q.Picture)
	if err != nil {
		return err
	}

	return c.s.changePicture(pic, q)
}

func (c *client) RenderSetPictureClipRectangles(q *proto.RenderSetPictureClipRectanglesRequest) error {
	pic, err := c.s.picture(q.Picture)
	if err != nil {
		return err
	}

	r := wireRects(q.Rectangles, 0, 0)

	pic.clip, pic.clipX, pic.clipY = &r, int(q.ClipXOrigin), int(q.ClipYOrigin)

	return nil
}

func (c *client) RenderFreePicture(q *proto.RenderFreePictureRequest) error {
	if _, err := c.s.picture(q.Picture); err != nil {
		return err
	}

	c.s.drop(uint32(q.Picture))

	return nil
}

func (c *client) RenderComposite(q *proto.RenderCompositeRequest) error {
	s := c.s

	src, err := s.picture(q.Src)
	if err != nil {
		return err
	}

	dst, err := s.picture(q.Dst)
	if err != nil {
		return err
	}

	var mask *picture

	if q.Mask != proto.RenderPictureNone {
		if mask, err = s.picture(q.Mask); err != nil {
			return err
		}
	}

	return s.composite(q.Op, src, mask, dst, int(q.SrcX), int(q.SrcY), int(q.MaskX), int(q.MaskY), int(q.DstX), int(q.DstY), int(q.Width), int(q.Height))
}

func (c *client) RenderFillRectangles(q *proto.RenderFillRectanglesRequest) error {
	s := c.s

	dst, err := s.picture(q.Dst)
	if err != nil {
		return err
	}

	src := &picture{color: premultiplied(q.Color)}

	for _, rc := range q.Rects {
		if err := s.composite(q.Op, src, nil, dst, 0, 0, 0, 0, int(rc.X), int(rc.Y), int(rc.Width), int(rc.Height)); err != nil {
			return err
		}
	}

	if !validOp(q.Op) {
		return bad(proto.RenderBadPictOp, uint32(q.Op))
	}

	return nil
}

func (c *client) RenderCreateCursor(q *proto.RenderCreateCursorRequest) error {
	s := c.s

	if err := c.fresh(uint32(q.Cid)); err != nil {
		return err
	}

	src, err := s.picture(q.Source)
	if err != nil {
		return err
	}

	if src.cv == nil {
		return bad(proto.BadMatch, 0)
	}

	_, _, width, height := src.origin()
	if int(q.X) > width || int(q.Y) > height || width > maxCursorSide || height > maxCursorSide {
		return bad(proto.BadMatch, 0)
	}

	plain := &picture{cv: src.cv, win: src.win, depth: src.depth}
	cu := &cursor{id: q.Cid, width: width, height: height, hotX: int(q.X), hotY: int(q.Y), argb: make([]uint32, width*height)}

	for y := range height {
		plain.fetch(cu.argb[y*width:][:width], 0, y)
	}

	s.res[uint32(cu.id)] = cu

	return nil
}

func (c *client) RenderCreateAnimCursor(q *proto.RenderCreateAnimCursorRequest) error {
	s := c.s

	if err := c.fresh(uint32(q.Cid)); err != nil {
		return err
	}

	if len(q.Cursors) == 0 {
		return bad(proto.BadValue, 0)
	}

	frames := make([]cursorFrame, 0, len(q.Cursors))

	for _, e := range q.Cursors {
		cu, err := s.cursor(e.Cursor)
		if err != nil {
			return err
		}

		if len(cu.frames) != 0 {
			return bad(proto.BadMatch, 0)
		}

		frames = append(frames, cursorFrame{cu, time.Duration(e.Delay) * time.Millisecond})
	}

	cu := *frames[0].cu
	cu.id, cu.shape, cu.name, cu.serial, cu.frames = q.Cid, nil, proto.AtomNone, 0, frames
	s.res[uint32(cu.id)] = &cu

	return nil
}

func (c *client) RenderSetPictureTransform(q *proto.RenderSetPictureTransformRequest) error {
	pic, err := c.s.picture(q.Picture)
	if err != nil {
		return err
	}

	t := q.Transform
	m := [9]float64{
		fixed(t.Matrix11), fixed(t.Matrix12), fixed(t.Matrix13),
		fixed(t.Matrix21), fixed(t.Matrix22), fixed(t.Matrix23),
		fixed(t.Matrix31), fixed(t.Matrix32), fixed(t.Matrix33),
	}

	if m == [9]float64{1, 0, 0, 0, 1, 0, 0, 0, 1} {
		pic.matrix = nil
	} else {
		pic.matrix = &m
	}

	return nil
}

func (c *client) RenderQueryFilters(q *proto.RenderQueryFiltersRequest) (*proto.RenderQueryFiltersReply, error) {
	if _, _, err := c.s.drawable(q.Drawable); err != nil {
		return nil, err
	}

	reply := &proto.RenderQueryFiltersReply{}

	for _, f := range filters {
		reply.Aliases = append(reply.Aliases, f.alias)
		reply.Filters = append(reply.Filters, proto.Str{Name: f.name})
	}

	return reply, nil
}

func (c *client) RenderSetPictureFilter(q *proto.RenderSetPictureFilterRequest) error {
	pic, err := c.s.picture(q.Picture)
	if err != nil {
		return err
	}

	for _, f := range filters {
		if f.name == q.Filter {
			if len(q.Values) != 0 {
				return bad(proto.BadMatch, 0)
			}

			pic.bilinear = f.bilinear

			return nil
		}
	}

	return bad(proto.BadName, 0)
}

func (c *client) RenderCreateSolidFill(q *proto.RenderCreateSolidFillRequest) error {
	if err := c.fresh(uint32(q.Picture)); err != nil {
		return err
	}

	c.s.res[uint32(q.Picture)] = &picture{id: q.Picture, depth: 32, color: premultiplied(q.Color)}

	return nil
}

func (c *client) gradient(id proto.RenderPicture, stops []proto.RenderFixed, colors []proto.RenderColor) (*gradient, error) {
	if err := c.fresh(uint32(id)); err != nil {
		return nil, err
	}

	if len(stops) == 0 || len(stops) != len(colors) {
		return nil, bad(proto.BadValue, 0)
	}

	g := &gradient{pic: &picture{id: id, depth: 32}}

	for i, st := range stops {
		if st < 0 || st > 1<<16 || i > 0 && st < stops[i-1] {
			return nil, bad(proto.BadValue, uint32(st))
		}

		col := colors[i]
		g.stops = append(g.stops, fixed(st))
		g.colors = append(g.colors, [4]float64{float64(col.Alpha) / 65535, float64(col.Red) / 65535, float64(col.Green) / 65535, float64(col.Blue) / 65535})
	}

	c.s.res[uint32(id)] = g.pic

	return g, nil
}

func (g *gradient) at(t float64) uint32 {
	if math.IsNaN(t) {
		return 0
	}

	switch g.pic.repeat {
	case proto.RenderRepeatNormal:
		t -= math.Floor(t)
	case proto.RenderRepeatPad:
		t = min(1, max(0, t))
	case proto.RenderRepeatReflect:
		if t = math.Mod(math.Abs(t), 2); t > 1 {
			t = 2 - t
		}
	default:
		if t < 0 || t > 1 {
			return 0
		}
	}

	last := len(g.stops) - 1
	col := g.colors[last]

	switch i, _ := slices.BinarySearch(g.stops, t); {
	case i == 0:
		col = g.colors[0]
	case i <= last:
		a, b := g.colors[i-1], g.colors[i]
		f := (t - g.stops[i-1]) / (g.stops[i] - g.stops[i-1])

		for k := range col {
			col[k] = a[k] + (b[k]-a[k])*f
		}
	}

	pack := func(v float64) uint32 { return uint32(v*col[0]*255 + 0.5) }

	return uint32(col[0]*255+0.5)<<24 | pack(col[1])<<16 | pack(col[2])<<8 | pack(col[3])
}

func (c *client) RenderCreateLinearGradient(q *proto.RenderCreateLinearGradientRequest) error {
	g, err := c.gradient(q.Picture, q.Stops, q.Colors)
	if err != nil {
		return err
	}

	x1, y1 := fixed(q.P1.X), fixed(q.P1.Y)
	dx, dy := fixed(q.P2.X)-x1, fixed(q.P2.Y)-y1
	length := dx*dx + dy*dy

	g.pic.shade = func(x, y float64) uint32 {
		if length == 0 {
			return 0
		}

		return g.at(((x-x1)*dx + (y-y1)*dy) / length)
	}

	return nil
}

func (c *client) RenderCreateRadialGradient(q *proto.RenderCreateRadialGradientRequest) error {
	g, err := c.gradient(q.Picture, q.Stops, q.Colors)
	if err != nil {
		return err
	}

	x1, y1, r1 := fixed(q.Inner.X), fixed(q.Inner.Y), fixed(q.InnerRadius)
	cdx, cdy, dr := fixed(q.Outer.X)-x1, fixed(q.Outer.Y)-y1, fixed(q.OuterRadius)-r1
	a := cdx*cdx + cdy*cdy - dr*dr

	g.pic.shade = func(x, y float64) uint32 {
		pdx, pdy := x-x1, y-y1
		b := pdx*cdx + pdy*cdy + r1*dr
		cc := pdx*pdx + pdy*pdy - r1*r1
		usable := func(t float64) bool {
			return r1+t*dr >= 0 && (g.pic.repeat != proto.RenderRepeatNone || t >= 0 && t <= 1)
		}

		if a == 0 {
			if t := cc / (2 * b); b != 0 && usable(t) {
				return g.at(t)
			}

			return 0
		}

		disc := b*b - a*cc
		if disc < 0 {
			return 0
		}

		root := math.Sqrt(disc)
		t0, t1 := (b+root)/a, (b-root)/a

		switch {
		case usable(max(t0, t1)):
			return g.at(max(t0, t1))
		case usable(min(t0, t1)):
			return g.at(min(t0, t1))
		}

		return 0
	}

	return nil
}

func (c *client) RenderCreateConicalGradient(q *proto.RenderCreateConicalGradientRequest) error {
	g, err := c.gradient(q.Picture, q.Stops, q.Colors)
	if err != nil {
		return err
	}

	cx, cy, angle := fixed(q.Center.X), fixed(q.Center.Y), fixed(q.Angle)*math.Pi/180

	g.pic.shade = func(x, y float64) uint32 {
		t := 1 - (math.Atan2(y-cy, x-cx)+angle)/(2*math.Pi)
		return g.at(t - math.Floor(t))
	}

	return nil
}
