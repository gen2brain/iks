package iks

import (
	"bufio"
	"compress/gzip"
	"embed"
	"strconv"
	"strings"

	"github.com/gen2brain/iks/internal/proto"
)

//go:embed fonts/*.bdf.gz
var fontData embed.FS

const (
	latinSuffix   = "-iso8859-1"
	unicodeSuffix = "-iso10646-1"
)

type glyphRun struct {
	y, x0, x1 int
}

type glyph struct {
	info    proto.Charinfo
	width   int
	height  int
	bits    []bool
	runs    []glyphRun
	scanned bool
}

func (g *glyph) scan() {
	g.scanned = true

	for row := range g.height {
		start := -1

		for col := 0; col <= g.width; col++ {
			on := col < g.width && g.bits[row*g.width+col]

			switch {
			case on && start < 0:
				start = col
			case !on && start >= 0:
				g.runs = append(g.runs, glyphRun{row, start, col})
				start = -1
			}
		}
	}
}

type fontProp struct {
	name  string
	text  string
	value int
	isInt bool
}

type face struct {
	ascent      int
	descent     int
	defaultChar uint16
	glyphs      map[uint16]*glyph
	pages       [256]*[256]*glyph
	props       []fontProp
}

func (fc *face) at(code uint16) *glyph {
	if page := fc.pages[code>>8]; page != nil {
		return page[code&0xff]
	}

	return nil
}

type font struct {
	id    proto.Font
	name  string
	face  *face
	last  uint16
	min   proto.Charinfo
	max   proto.Charinfo
	exist bool
}

type fontName struct {
	name string
	file string
	last uint16
}

func parseBDF(name string) (*face, error) {
	f, err := fontData.Open("fonts/" + name + ".bdf.gz")
	if err != nil {
		return nil, err
	}

	defer f.Close()

	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}

	fc := &face{glyphs: map[uint16]*glyph{}}

	var g *glyph

	code, row, inProps, inBitmap := -1, 0, false, false

	sc := bufio.NewScanner(zr)
	for sc.Scan() {
		line := sc.Text()
		key, rest, _ := strings.Cut(line, " ")
		args := strings.Fields(rest)

		num := func(i int) int {
			if i >= len(args) {
				return 0
			}

			v, _ := strconv.Atoi(args[i])

			return v
		}

		switch {
		case key == "STARTPROPERTIES":
			inProps = true
		case key == "ENDPROPERTIES":
			inProps = false
		case inProps:
			p := fontProp{name: key}

			if strings.HasPrefix(rest, "\"") {
				p.text = strings.ReplaceAll(strings.Trim(rest, "\""), "\"\"", "\"")
			} else {
				p.value, p.isInt = num(0), true
			}

			switch key {
			case "FONT_ASCENT":
				fc.ascent = p.value
			case "FONT_DESCENT":
				fc.descent = p.value
			case "DEFAULT_CHAR":
				fc.defaultChar = uint16(p.value)
			}

			fc.props = append(fc.props, p)
		case key == "STARTCHAR":
			g, code = &glyph{}, -1
		case key == "ENCODING":
			if code = num(0); code == -1 && len(args) > 1 {
				code = num(1)
			}
		case key == "DWIDTH" && g != nil:
			g.info.CharacterWidth = int16(num(0))
		case key == "BBX" && g != nil:
			g.width, g.height = num(0), num(1)
			g.info.LeftSideBearing = int16(num(2))
			g.info.RightSideBearing = int16(num(2) + g.width)
			g.info.Ascent = int16(num(3) + g.height)
			g.info.Descent = int16(-num(3))
			g.bits = make([]bool, g.width*g.height)
		case key == "BITMAP":
			inBitmap, row = true, 0
		case key == "ENDCHAR":
			if g != nil && code >= 0 && code <= 0xffff {
				fc.glyphs[uint16(code)] = g
			}

			g, inBitmap = nil, false
		case inBitmap && g != nil && row < g.height:
			for x := range g.width {
				if x/4 >= len(line) {
					break
				}

				v, _ := strconv.ParseUint(line[x/4:x/4+1], 16, 8)
				g.bits[row*g.width+x] = v&(8>>(x%4)) != 0
			}

			row++
		}
	}

	for code, g := range fc.glyphs {
		if fc.pages[code>>8] == nil {
			fc.pages[code>>8] = new([256]*glyph)
		}

		fc.pages[code>>8][code&0xff] = g
	}

	return fc, sc.Err()
}

func (s *Server) fontNames() []fontName {
	if s.fontList != nil {
		return s.fontList
	}

	add := func(name, file string, last uint16) {
		s.fontList = append(s.fontList, fontName{name, file, last})
	}

	add("fixed", "6x13", 0xff)
	add("cursor", "cursor", 0xff)

	add("variable", "helvB12", 0xff)

	for _, f := range fontFiles {
		if base, wide := strings.CutSuffix(f.name, unicodeSuffix); wide {
			add(base+latinSuffix, f.file, 0xff)
			add(base+unicodeSuffix, f.file, 0xffff)
		} else {
			add(f.name, f.file, 0xff)
		}

		if f.alias != "" {
			add(f.alias, f.file, 0xff)
		}
	}

	return s.fontList
}

func match(pattern, name string) bool {
	p, n := 0, 0
	star, mark := -1, 0

	for n < len(name) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, n
			p++
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == name[n]):
			p++
			n++
		case star >= 0:
			mark++
			p, n = star+1, mark
		default:
			return false
		}
	}

	for p < len(pattern) && pattern[p] == '*' {
		p++
	}

	return p == len(pattern)
}

func (s *Server) matchFonts(pattern string, limit int) []fontName {
	var out []fontName

	pattern = strings.ToLower(pattern)

	for _, fn := range s.fontNames() {
		if len(out) >= limit {
			break
		}

		if match(pattern, fn.name) {
			out = append(out, fn)
		}
	}

	return out
}

func (s *Server) loadFont(fn fontName) (*font, error) {
	fc := s.faces[fn.file]

	if fc == nil {
		var err error

		if fc, err = parseBDF(fn.file); err != nil {
			return nil, err
		}

		if s.faces == nil {
			s.faces = map[string]*face{}
		}

		s.faces[fn.file] = fc
	}

	f := &font{name: fn.name, face: fc, last: fn.last, exist: true}
	first := true

	top := uint16(0)

	for code, g := range fc.glyphs {
		if code > fn.last {
			continue
		}

		top = max(top, code)

		if first {
			f.min, f.max, first = g.info, g.info, false
			continue
		}

		f.min.LeftSideBearing, f.max.LeftSideBearing = min(f.min.LeftSideBearing, g.info.LeftSideBearing), max(f.max.LeftSideBearing, g.info.LeftSideBearing)
		f.min.RightSideBearing, f.max.RightSideBearing = min(f.min.RightSideBearing, g.info.RightSideBearing), max(f.max.RightSideBearing, g.info.RightSideBearing)
		f.min.CharacterWidth, f.max.CharacterWidth = min(f.min.CharacterWidth, g.info.CharacterWidth), max(f.max.CharacterWidth, g.info.CharacterWidth)
		f.min.Ascent, f.max.Ascent = min(f.min.Ascent, g.info.Ascent), max(f.max.Ascent, g.info.Ascent)
		f.min.Descent, f.max.Descent = min(f.min.Descent, g.info.Descent), max(f.max.Descent, g.info.Descent)
	}

	if f.last > 0xff {
		f.last = top | 0xff
	}

	for code := range uint32(f.last) + 1 {
		if fc.glyphs[uint16(code)] == nil {
			f.exist = false
			break
		}
	}

	return f, nil
}

func (s *Server) defaultFont() *font {
	if s.fixed == nil {
		s.fixed, _ = s.loadFont(s.fontNames()[0])
	}

	return s.fixed
}

func (s *Server) titleFont() *font {
	if s.wide == nil {
		s.wide, _ = s.loadFont(fontName{file: "6x13", last: 0xffff})
	}

	return s.wide
}

func (s *Server) font(id proto.Font) (*font, error) {
	if f, ok := s.res[uint32(id)].(*font); ok {
		return f, nil
	}

	return nil, bad(proto.BadFont, uint32(id))
}

func (s *Server) fontable(id proto.Fontable) (*font, error) {
	switch r := s.res[uint32(id)].(type) {
	case *font:
		return r, nil
	case *gc:
		return s.gcFont(r), nil
	}

	return nil, bad(proto.BadFont, uint32(id))
}

func (s *Server) gcFont(g *gc) *font {
	if g.font != nil {
		return g.font
	}

	return s.defaultFont()
}

func (f *font) glyph(code uint16) *glyph {
	if code <= f.last {
		if g := f.face.at(code); g != nil {
			return g
		}
	}

	if f.face.defaultChar <= f.last {
		return f.face.at(f.face.defaultChar)
	}

	return nil
}

func (s *Server) fontProps(f *font) []proto.Fontprop {
	props := []proto.Fontprop{{Name: proto.AtomFONT, Value: uint32(s.intern(f.name))}}

	for _, p := range f.face.props {
		if p.name == "FONT" {
			continue
		}

		value := uint32(p.value)
		if !p.isInt {
			value = uint32(s.intern(p.text))
		}

		props = append(props, proto.Fontprop{Name: s.intern(p.name), Value: value})
	}

	return props
}

func (s *Server) queryFont(f *font, infos bool) *proto.QueryFontReply {
	reply := &proto.QueryFontReply{
		MinBounds:      f.min,
		MaxBounds:      f.max,
		MaxCharOrByte2: 0xff,
		DefaultChar:    f.face.defaultChar,
		DrawDirection:  proto.FontDrawLeftToRight,
		MaxByte1:       uint8(f.last >> 8),
		AllCharsExist:  f.exist,
		FontAscent:     int16(f.face.ascent),
		FontDescent:    int16(f.face.descent),
		Properties:     s.fontProps(f),
	}

	if infos && !(f.exist && f.min == f.max) {
		reply.CharInfos = make([]proto.Charinfo, int(f.last)+1)

		for code, g := range f.face.glyphs {
			if code <= f.last {
				reply.CharInfos[code] = g.info
			}
		}
	}

	return reply
}

func (c *client) OpenFont(q *proto.OpenFontRequest) error {
	s := c.s

	if err := c.fresh(uint32(q.Fid)); err != nil {
		return err
	}

	found := s.matchFonts(q.Name, 1)
	if len(found) == 0 {
		return bad(proto.BadName, 0)
	}

	f, err := s.loadFont(found[0])
	if err != nil {
		return bad(proto.BadAlloc, 0)
	}

	f.id = q.Fid
	s.res[uint32(q.Fid)] = f

	return nil
}

func (c *client) CloseFont(q *proto.CloseFontRequest) error {
	if _, err := c.s.font(q.Font); err != nil {
		return err
	}

	delete(c.s.res, uint32(q.Font))

	return nil
}

func (c *client) QueryFont(q *proto.QueryFontRequest) (*proto.QueryFontReply, error) {
	f, err := c.s.fontable(q.Font)
	if err != nil {
		return nil, err
	}

	return c.s.queryFont(f, true), nil
}

func (c *client) QueryTextExtents(q *proto.QueryTextExtentsRequest) (*proto.QueryTextExtentsReply, error) {
	f, err := c.s.fontable(q.Font)
	if err != nil {
		return nil, err
	}

	text := q.String
	if q.OddLength && len(text) > 0 {
		text = text[:len(text)-1]
	}

	reply := &proto.QueryTextExtentsReply{DrawDirection: proto.FontDrawLeftToRight, FontAscent: int16(f.face.ascent), FontDescent: int16(f.face.descent)}
	first := true

	for _, ch := range text {
		g := f.glyph(uint16(ch.Byte1)<<8 | uint16(ch.Byte2))
		if g == nil {
			continue
		}

		left := reply.OverallWidth + int32(g.info.LeftSideBearing)
		right := reply.OverallWidth + int32(g.info.RightSideBearing)

		if first {
			reply.OverallAscent, reply.OverallDescent, reply.OverallLeft, reply.OverallRight, first = g.info.Ascent, g.info.Descent, left, right, false
		} else {
			reply.OverallAscent, reply.OverallDescent = max(reply.OverallAscent, g.info.Ascent), max(reply.OverallDescent, g.info.Descent)
			reply.OverallLeft, reply.OverallRight = min(reply.OverallLeft, left), max(reply.OverallRight, right)
		}

		reply.OverallWidth += int32(g.info.CharacterWidth)
	}

	return reply, nil
}

func (c *client) ListFonts(q *proto.ListFontsRequest) (*proto.ListFontsReply, error) {
	reply := &proto.ListFontsReply{}

	for _, fn := range c.s.matchFonts(q.Pattern, int(q.MaxNames)) {
		reply.Names = append(reply.Names, proto.Str{Name: fn.name})
	}

	return reply, nil
}

func (c *client) ListFontsWithInfo(q *proto.ListFontsWithInfoRequest) (*proto.ListFontsWithInfoReply, error) {
	s := c.s
	found := s.matchFonts(q.Pattern, int(q.MaxNames))

	for i, fn := range found {
		f, err := s.loadFont(fn)
		if err != nil {
			continue
		}

		info := s.queryFont(f, false)

		(&proto.ListFontsWithInfoReply{
			MinBounds: info.MinBounds, MaxBounds: info.MaxBounds, MinCharOrByte2: info.MinCharOrByte2, MaxCharOrByte2: info.MaxCharOrByte2,
			DefaultChar: info.DefaultChar, DrawDirection: info.DrawDirection, MinByte1: info.MinByte1, MaxByte1: info.MaxByte1,
			AllCharsExist: info.AllCharsExist, FontAscent: info.FontAscent, FontDescent: info.FontDescent,
			RepliesHint: uint32(len(found) - 1 - i), Properties: info.Properties, Name: fn.name,
		}).Encode(c.w, uint16(c.seq))
	}

	return &proto.ListFontsWithInfoReply{}, nil
}

const builtinFonts = "built-ins"

func (c *client) SetFontPath(q *proto.SetFontPathRequest) error {
	for _, element := range q.Font {
		if element.Name != builtinFonts {
			return bad(proto.BadValue, 0)
		}
	}

	return nil
}

func (p *painter) glyph(g *glyph, x, y int) {
	left, top := x+int(g.info.LeftSideBearing)+p.ox, y-int(g.info.Ascent)+p.oy

	box := rect{left, top, left + g.width, top + g.height}
	if box.intersect(p.bounds()).empty() {
		return
	}

	if !p.touch(box) {
		return
	}

	var walls []int

	row := -1

	if !g.scanned {
		g.scan()
	}

	for _, r := range g.runs {
		if r.y != row {
			row, walls = r.y, p.walls(top+r.y)
		}

		for k := 0; k+1 < len(walls); k += 2 {
			if a, b := max(walls[k], left+r.x0), min(walls[k+1], left+r.x1); a < b {
				p.run(a, b, top+r.y)
			}
		}
	}
}

func (p *painter) text(f *font, x, y int, codes []uint16) int {
	for _, code := range codes {
		if g := f.glyph(code); g != nil {
			p.glyph(g, x, y)
			x += int(g.info.CharacterWidth)
		}
	}

	return x
}

func (s *Server) polyText(drawable proto.Drawable, gid proto.Gcontext, x, y int, items []byte, wide bool) error {
	p, g, err := s.painter(drawable, gid)
	if err != nil {
		return err
	}

	f := s.gcFont(g)
	size := 1

	if wide {
		size = 2
	}

	for len(items) >= 2 {
		n := int(items[0])

		if n == 255 {
			if len(items) < 5 {
				return proto.ErrLength
			}

			id := proto.Font(uint32(items[1])<<24 | uint32(items[2])<<16 | uint32(items[3])<<8 | uint32(items[4]))

			if f, err = s.font(id); err != nil {
				return err
			}

			g.font = f
			items = items[5:]

			continue
		}

		if len(items) < 2+n*size {
			return proto.ErrLength
		}

		x += int(int8(items[1]))

		codes := make([]uint16, n)
		for i := range codes {
			if wide {
				codes[i] = uint16(items[2+i*2])<<8 | uint16(items[3+i*2])
			} else {
				codes[i] = uint16(items[2+i])
			}
		}

		x = p.text(f, x, y, codes)
		items = items[2+n*size:]
	}

	return nil
}

func (c *client) PolyText8(q *proto.PolyText8Request) error {
	return c.s.polyText(q.Drawable, q.Gc, int(q.X), int(q.Y), q.Items, false)
}

func (c *client) PolyText16(q *proto.PolyText16Request) error {
	return c.s.polyText(q.Drawable, q.Gc, int(q.X), int(q.Y), q.Items, true)
}

func (s *Server) imageText(drawable proto.Drawable, gid proto.Gcontext, x, y int, codes []uint16) error {
	p, g, err := s.painter(drawable, gid)
	if err != nil {
		return err
	}

	f := s.gcFont(g)
	width := 0

	for _, code := range codes {
		if gl := f.glyph(code); gl != nil {
			width += int(gl.info.CharacterWidth)
		}
	}

	q := *p
	q.function, q.style, q.fg = proto.GXCopy, proto.FillStyleSolid, g.bg
	q.fill(rect{x, y - f.face.ascent, x + width, y + f.face.descent})

	q.fg = g.fg
	q.text(f, x, y, codes)

	return nil
}

func (c *client) ImageText8(q *proto.ImageText8Request) error {
	var buf [256]uint16

	codes := buf[:min(len(q.String), len(buf))]
	for i := range codes {
		codes[i] = uint16(q.String[i])
	}

	return c.s.imageText(q.Drawable, q.Gc, int(q.X), int(q.Y), codes)
}

func (c *client) ImageText16(q *proto.ImageText16Request) error {
	codes := make([]uint16, len(q.String))
	for i, ch := range q.String {
		codes[i] = uint16(ch.Byte1)<<8 | uint16(ch.Byte2)
	}

	return c.s.imageText(q.Drawable, q.Gc, int(q.X), int(q.Y), codes)
}
