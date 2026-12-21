package iks

import (
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

const fixesVersion = 4

var fixesRequests = [fixesVersion + 1]uint8{
	proto.XFixesOpQueryVersion + 1,
	proto.XFixesOpGetCursorImage + 1,
	proto.XFixesOpChangeCursorByName + 1,
	proto.XFixesOpExpandRegion + 1,
	proto.XFixesOpShowCursor + 1,
}

type fixRegion struct {
	region
}

type saved struct {
	w      *window
	toRoot bool
	unmap  bool
}

type selectionWatch struct {
	c         *client
	w         *window
	selection proto.Atom
	mask      uint32
}

type cursorWatch struct {
	c *client
	w *window
}

var hiddenCursor = &CursorImage{}

func (s *Server) fixRegion(id proto.XFixesRegion) (*fixRegion, error) {
	if r, ok := s.res[uint32(id)].(*fixRegion); ok {
		return r, nil
	}

	return nil, bad(proto.XFixesBadRegion, uint32(id))
}

func rectangles(list []proto.Rectangle) region {
	return wireRects(list, 0, 0)
}

func rectangle(r rect) proto.Rectangle {
	return proto.Rectangle{X: int16(r.x0), Y: int16(r.y0), Width: uint16(r.x1 - r.x0), Height: uint16(r.y1 - r.y0)}
}

func (s *Server) selectionNotify(selection proto.Atom, sel *selection, subtype uint8) {
	if s.clip != nil && subtype == proto.XFixesSelectionEventSetSelectionOwner {
		s.clip.owned(selection, sel)
	}

	owner := proto.Window(proto.WindowNone)
	if sel.owner != nil {
		owner = sel.owner.id
	}

	for _, sw := range s.selWatch {
		if sw.selection == selection && sw.mask&(1<<subtype) != 0 {
			sw.c.send(&proto.XFixesSelectionNotifyEvent{
				Subtype: subtype, Window: sw.w.id, Owner: owner, Selection: selection,
				Timestamp: s.now(), SelectionTimestamp: proto.Timestamp(sel.time),
			})
		}
	}
}

func (s *Server) serial(cu *cursor) uint32 {
	if cu.serial == 0 {
		s.serials++
		cu.serial = s.serials
	}

	return cu.serial
}

func (s *Server) cursorNotify(cu *cursor) {
	for _, cw := range s.cursorWatch {
		cw.c.send(&proto.XFixesCursorNotifyEvent{
			Subtype: proto.XFixesCursorNotifyDisplayCursor, Window: cw.w.id, CursorSerial: s.serial(cu), Timestamp: s.now(), Name: cu.name,
		})
	}
}

func (s *Server) unwatch(c *client, w *window) {
	s.selWatch = slices.DeleteFunc(s.selWatch, func(sw selectionWatch) bool { return sw.c == c || sw.w == w })
	s.cursorWatch = slices.DeleteFunc(s.cursorWatch, func(cw cursorWatch) bool { return cw.c == c || cw.w == w })

	if c != nil && slices.Contains(s.hides, c) {
		s.hides = slices.DeleteFunc(s.hides, func(o *client) bool { return o == c })
		s.signal()
	}
}

func (c *client) fixes(minor uint8, r *proto.Reader) error {
	if minor >= fixesRequests[c.fixesVersion] {
		return bad(proto.BadRequest, 0)
	}

	return proto.DispatchXFixes(c, minor, r, c.w, uint16(c.seq))
}

func (c *client) XFixesQueryVersion(q *proto.XFixesQueryVersionRequest) (*proto.XFixesQueryVersionReply, error) {
	reply := &proto.XFixesQueryVersionReply{MajorVersion: fixesVersion}
	if q.ClientMajorVersion < fixesVersion {
		reply.MajorVersion, reply.MinorVersion = q.ClientMajorVersion, q.ClientMinorVersion
	}

	c.fixesVersion = max(1, reply.MajorVersion)

	return reply, nil
}

func (c *client) XFixesChangeSaveSet(q *proto.XFixesChangeSaveSetRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	if c.owns(uint32(w.id)) {
		return bad(proto.BadMatch, 0)
	}

	if q.Mode > proto.XFixesSaveSetModeDelete {
		return bad(proto.BadValue, uint32(q.Mode))
	}

	if q.Target > proto.XFixesSaveSetTargetRoot {
		return bad(proto.BadValue, uint32(q.Target))
	}

	if q.Map > proto.XFixesSaveSetMappingUnmap {
		return bad(proto.BadValue, uint32(q.Map))
	}

	c.saveSet = slices.DeleteFunc(c.saveSet, func(o saved) bool { return o.w == w })

	if q.Mode == proto.XFixesSaveSetModeInsert {
		c.saveSet = append(c.saveSet, saved{w, q.Target == proto.XFixesSaveSetTargetRoot, q.Map == proto.XFixesSaveSetMappingUnmap})
	}

	return nil
}

func (c *client) XFixesSelectSelectionInput(q *proto.XFixesSelectSelectionInputRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	if err := s.atom(q.Selection); err != nil {
		return err
	}

	if q.EventMask&^(proto.XFixesSelectionEventMaskSelectionClientClose<<1-1) != 0 {
		return bad(proto.BadValue, q.EventMask)
	}

	s.selWatch = slices.DeleteFunc(s.selWatch, func(sw selectionWatch) bool { return sw.c == c && sw.w == w && sw.selection == q.Selection })

	if q.EventMask != 0 {
		s.selWatch = append(s.selWatch, selectionWatch{c, w, q.Selection, q.EventMask})
	}

	return nil
}

func (c *client) XFixesSelectCursorInput(q *proto.XFixesSelectCursorInputRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	if q.EventMask&^proto.XFixesCursorNotifyMaskDisplayCursor != 0 {
		return bad(proto.BadValue, q.EventMask)
	}

	s.cursorWatch = slices.DeleteFunc(s.cursorWatch, func(cw cursorWatch) bool { return cw.c == c && cw.w == w })

	if q.EventMask != 0 {
		s.cursorWatch = append(s.cursorWatch, cursorWatch{c, w})
	}

	return nil
}

func (c *client) XFixesGetCursorImageAndName(q *proto.XFixesGetCursorImageAndNameRequest) (*proto.XFixesGetCursorImageAndNameReply, error) {
	s := c.s
	cu, frame := s.currentCursor(), s.displayed()

	reply := &proto.XFixesGetCursorImageAndNameReply{
		X: s.pointer.x, Y: s.pointer.y, Width: uint16(frame.width), Height: uint16(frame.height), Xhot: uint16(frame.hotX), Yhot: uint16(frame.hotY),
		CursorSerial: s.serial(cu), CursorAtom: cu.name, CursorImage: frame.image(),
	}

	if cu.name != proto.AtomNone {
		reply.Name = s.atoms[cu.name]
	}

	return reply, nil
}

func (c *client) XFixesGetCursorImage(q *proto.XFixesGetCursorImageRequest) (*proto.XFixesGetCursorImageReply, error) {
	full, _ := c.XFixesGetCursorImageAndName(nil)

	return &proto.XFixesGetCursorImageReply{
		X: full.X, Y: full.Y, Width: full.Width, Height: full.Height, Xhot: full.Xhot, Yhot: full.Yhot,
		CursorSerial: full.CursorSerial, CursorImage: full.CursorImage,
	}, nil
}

func (c *client) newRegion(id proto.XFixesRegion, r region) error {
	if err := c.fresh(uint32(id)); err != nil {
		return err
	}

	c.s.res[uint32(id)] = &fixRegion{r}

	return nil
}

func (c *client) XFixesCreateRegion(q *proto.XFixesCreateRegionRequest) error {
	return c.newRegion(q.Region, rectangles(q.Rectangles))
}

func (c *client) XFixesCreateRegionFromBitmap(q *proto.XFixesCreateRegionFromBitmapRequest) error {
	pm, err := c.s.pixmap(q.Bitmap)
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

	return c.newRegion(q.Region, r)
}

func (c *client) XFixesCreateRegionFromWindow(q *proto.XFixesCreateRegionFromWindowRequest) error {
	w, err := c.s.shapeTarget(q.Window, q.Kind)
	if err != nil {
		return err
	}

	return c.newRegion(q.Region, w.shapeRegion(q.Kind))
}

func (c *client) XFixesCreateRegionFromGC(q *proto.XFixesCreateRegionFromGCRequest) error {
	g, err := c.s.gc(q.Gc)
	if err != nil {
		return err
	}

	if g.clip == nil {
		return bad(proto.BadImplementation, 0)
	}

	return c.newRegion(q.Region, *g.clip)
}

func (c *client) XFixesCreateRegionFromPicture(q *proto.XFixesCreateRegionFromPictureRequest) error {
	pic, err := c.s.picture(q.Picture)
	if err != nil {
		return err
	}

	if pic.clip == nil {
		return bad(proto.BadImplementation, 0)
	}

	return c.newRegion(q.Region, *pic.clip)
}

func (c *client) XFixesDestroyRegion(q *proto.XFixesDestroyRegionRequest) error {
	if _, err := c.s.fixRegion(q.Region); err != nil {
		return err
	}

	delete(c.s.res, uint32(q.Region))

	return nil
}

func (c *client) XFixesSetRegion(q *proto.XFixesSetRegionRequest) error {
	r, err := c.s.fixRegion(q.Region)
	if err != nil {
		return err
	}

	r.region = rectangles(q.Rectangles)

	return nil
}

func (c *client) XFixesCopyRegion(q *proto.XFixesCopyRegionRequest) error {
	return c.regions(q.Source, q.Source, q.Destination, func(a, _ region) region { return a })
}

func (c *client) regions(first, second, into proto.XFixesRegion, op func(a, b region) region) error {
	a, err := c.s.fixRegion(first)
	if err != nil {
		return err
	}

	b, err := c.s.fixRegion(second)
	if err != nil {
		return err
	}

	dst, err := c.s.fixRegion(into)
	if err != nil {
		return err
	}

	dst.region = op(a.region, b.region)

	return nil
}

func (c *client) XFixesUnionRegion(q *proto.XFixesUnionRegionRequest) error {
	return c.regions(q.Source1, q.Source2, q.Destination, region.union)
}

func (c *client) XFixesIntersectRegion(q *proto.XFixesIntersectRegionRequest) error {
	return c.regions(q.Source1, q.Source2, q.Destination, region.intersect)
}

func (c *client) XFixesSubtractRegion(q *proto.XFixesSubtractRegionRequest) error {
	return c.regions(q.Source1, q.Source2, q.Destination, region.subtract)
}

func (c *client) XFixesInvertRegion(q *proto.XFixesInvertRegionRequest) error {
	return c.regions(q.Source, q.Source, q.Destination, func(a, _ region) region {
		return rectangles([]proto.Rectangle{q.Bounds}).subtract(a)
	})
}

func (c *client) XFixesTranslateRegion(q *proto.XFixesTranslateRegionRequest) error {
	r, err := c.s.fixRegion(q.Region)
	if err != nil {
		return err
	}

	r.region = r.translate(int(q.Dx), int(q.Dy))

	return nil
}

func (c *client) XFixesRegionExtents(q *proto.XFixesRegionExtentsRequest) error {
	return c.regions(q.Source, q.Source, q.Destination, func(a, _ region) region { return rectRegion(a.bounds()) })
}

func (c *client) XFixesFetchRegion(q *proto.XFixesFetchRegionRequest) (*proto.XFixesFetchRegionReply, error) {
	r, err := c.s.fixRegion(q.Region)
	if err != nil {
		return nil, err
	}

	reply := &proto.XFixesFetchRegionReply{Extents: rectangle(r.bounds())}

	for _, rc := range r.rects() {
		reply.Rectangles = append(reply.Rectangles, rectangle(rc))
	}

	return reply, nil
}

func (c *client) clipRegion(id proto.XFixesRegion) (*region, error) {
	if id == proto.XFixesRegionNone {
		return nil, nil
	}

	r, err := c.s.fixRegion(id)
	if err != nil {
		return nil, err
	}

	clip := r.region

	return &clip, nil
}

func (c *client) XFixesSetGCClipRegion(q *proto.XFixesSetGCClipRegionRequest) error {
	g, err := c.s.gc(q.Gc)
	if err != nil {
		return err
	}

	clip, err := c.clipRegion(q.Region)
	if err != nil {
		return err
	}

	g.clip, g.clipX, g.clipY = clip, int(q.XOrigin), int(q.YOrigin)

	return nil
}

func (c *client) XFixesSetWindowShapeRegion(q *proto.XFixesSetWindowShapeRegionRequest) error {
	s := c.s

	w, err := s.shapeTarget(q.Dest, q.DestKind)
	if err != nil {
		return err
	}

	clip, err := c.clipRegion(q.Region)
	if err != nil {
		return err
	}

	if clip != nil {
		moved := clip.translate(int(q.XOffset), int(q.YOffset))
		clip = &moved
	}

	return s.setShape(w, q.DestKind, proto.ShapeSOSet, clip)
}

func (c *client) XFixesSetPictureClipRegion(q *proto.XFixesSetPictureClipRegionRequest) error {
	pic, err := c.s.picture(q.Picture)
	if err != nil {
		return err
	}

	clip, err := c.clipRegion(q.Region)
	if err != nil {
		return err
	}

	pic.clip, pic.clipX, pic.clipY = clip, int(q.XOrigin), int(q.YOrigin)

	return nil
}

func (c *client) XFixesExpandRegion(q *proto.XFixesExpandRegionRequest) error {
	return c.regions(q.Source, q.Source, q.Destination, func(a, _ region) region {
		rects := a.rects()
		for i, rc := range rects {
			rects[i] = rect{rc.x0 - int(q.Left), rc.y0 - int(q.Top), rc.x1 + int(q.Right), rc.y1 + int(q.Bottom)}
		}

		return unionRects(rects)
	})
}

func (c *client) XFixesSetCursorName(q *proto.XFixesSetCursorNameRequest) error {
	cu, err := c.s.cursor(q.Cursor)
	if err != nil {
		return err
	}

	cu.name = c.s.intern(q.Name)

	return nil
}

func (c *client) XFixesGetCursorName(q *proto.XFixesGetCursorNameRequest) (*proto.XFixesGetCursorNameReply, error) {
	cu, err := c.s.cursor(q.Cursor)
	if err != nil {
		return nil, err
	}

	reply := &proto.XFixesGetCursorNameReply{Atom: cu.name}
	if cu.name != proto.AtomNone {
		reply.Name = c.s.atoms[cu.name]
	}

	return reply, nil
}

func (s *Server) replaceCursor(dst, src *cursor) {
	if dst == src {
		return
	}

	id, name := dst.id, dst.name
	*dst = *src
	dst.id, dst.name, dst.serial, dst.shape = id, name, 0, nil

	if s.shown == dst {
		s.shown = nil
	}
}

func (c *client) XFixesChangeCursor(q *proto.XFixesChangeCursorRequest) error {
	src, err := c.s.cursor(q.Source)
	if err != nil {
		return err
	}

	dst, err := c.s.cursor(q.Destination)
	if err != nil {
		return err
	}

	c.s.replaceCursor(dst, src)

	return nil
}

func (c *client) XFixesChangeCursorByName(q *proto.XFixesChangeCursorByNameRequest) error {
	s := c.s

	src, err := s.cursor(q.Src)
	if err != nil {
		return err
	}

	name, ok := s.atomIDs[q.Name]
	if !ok {
		return nil
	}

	for _, r := range s.res {
		if cu, ok := r.(*cursor); ok && cu.name == name {
			s.replaceCursor(cu, src)
		}
	}

	return nil
}

func (c *client) XFixesHideCursor(q *proto.XFixesHideCursorRequest) error {
	if _, err := c.s.window(q.Window); err != nil {
		return err
	}

	if len(c.s.hides) >= maxHides {
		return bad(proto.BadAlloc, 0)
	}

	c.s.hides = append(c.s.hides, c)
	c.s.signal()

	return nil
}

func (c *client) XFixesShowCursor(q *proto.XFixesShowCursorRequest) error {
	s := c.s

	if _, err := s.window(q.Window); err != nil {
		return err
	}

	i := slices.Index(s.hides, c)
	if i < 0 {
		return bad(proto.BadMatch, 0)
	}

	s.hides = slices.Delete(s.hides, i, i+1)
	s.signal()

	return nil
}

func (c *client) XFixesCreatePointerBarrier(q *proto.XFixesCreatePointerBarrierRequest) error {
	return bad(proto.BadRequest, 0)
}

func (c *client) XFixesDeletePointerBarrier(q *proto.XFixesDeletePointerBarrierRequest) error {
	return bad(proto.BadRequest, 0)
}

func (c *client) XFixesSetClientDisconnectMode(q *proto.XFixesSetClientDisconnectModeRequest) error {
	return bad(proto.BadRequest, 0)
}

func (c *client) XFixesGetClientDisconnectMode(q *proto.XFixesGetClientDisconnectModeRequest) (*proto.XFixesGetClientDisconnectModeReply, error) {
	return nil, bad(proto.BadRequest, 0)
}
