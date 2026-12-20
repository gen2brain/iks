package iks

import (
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

const damageMore = 0x80

type damage struct {
	id    proto.DamageDamage
	c     *client
	win   *window
	pm    *pixmap
	from  proto.Drawable
	level uint8
	area  region
}

func (s *Server) damageOf(id proto.DamageDamage) (*damage, error) {
	if d, ok := s.res[uint32(id)].(*damage); ok {
		return d, nil
	}

	return nil, bad(proto.DamageBadDamage, uint32(id))
}

func (s *Server) destroyDamage(d *damage) {
	s.damages = slices.DeleteFunc(s.damages, func(o *damage) bool { return o == d })

	if d.pm != nil {
		s.unref(d.pm)
	}
}

func (s *Server) undamage(w *window) {
	for _, d := range slices.Clone(s.damages) {
		if d.win == w {
			s.drop(uint32(d.id))
		}
	}
}

func (s *Server) tell(d *damage, rects []rect) {
	ev := proto.DamageNotifyEvent{Level: d.level, Drawable: d.from, Damage: d.id, Timestamp: s.now()}

	if d.win != nil {
		x, y := d.win.origin()
		ev.Geometry = proto.Rectangle{X: int16(x), Y: int16(y), Width: d.win.width, Height: d.win.height}
	} else {
		ev.Geometry = proto.Rectangle{Width: uint16(d.pm.width), Height: uint16(d.pm.height)}
	}

	if rects == nil {
		ev.Area = proto.Rectangle{Width: ev.Geometry.Width, Height: ev.Geometry.Height}
		d.c.send(&ev)

		return
	}

	for i, rc := range rects {
		one := ev
		one.Area = rectangle(rc)

		if i < len(rects)-1 {
			one.Level |= damageMore
		}

		d.c.send(&one)
	}
}

func (s *Server) record(d *damage, r region) {
	if r.empty() {
		return
	}

	switch d.level {
	case proto.DamageReportLevelRawRectangles:
		s.tell(d, r.rects())
	case proto.DamageReportLevelDeltaRectangles:
		if fresh := r.subtract(d.area); !fresh.empty() {
			d.area = d.area.union(r)
			s.tell(d, fresh.rects())
		}
	case proto.DamageReportLevelBoundingBox:
		before := d.area.bounds()
		d.area = d.area.union(r)

		if after := d.area.bounds(); after != before {
			s.tell(d, []rect{after})
		}
	case proto.DamageReportLevelNonEmpty:
		was := d.area.empty()
		d.area = d.area.union(r)

		if was {
			s.tell(d, nil)
		}
	}
}

func (s *Server) harm(cv *canvas, r region) {
	for _, d := range s.damages {
		switch {
		case d.pm != nil:
			if &d.pm.canvas == cv {
				s.record(d, r)
			}
		case d.win.cv == cv:
			s.record(d, r.intersect(d.win.whole).translate(-d.win.ox, -d.win.oy))
		}
	}
}

func (c *client) DamageQueryVersion(q *proto.DamageQueryVersionRequest) (*proto.DamageQueryVersionReply, error) {
	reply := &proto.DamageQueryVersionReply{MajorVersion: 1, MinorVersion: 1}
	if q.ClientMajorVersion == 1 {
		reply.MinorVersion = min(reply.MinorVersion, q.ClientMinorVersion)
	}

	return reply, nil
}

func (c *client) DamageCreate(q *proto.DamageCreateRequest) error {
	s := c.s

	if err := c.fresh(uint32(q.Damage)); err != nil {
		return err
	}

	d := &damage{id: q.Damage, c: c, from: q.Drawable, level: q.Level}

	switch r := s.res[uint32(q.Drawable)].(type) {
	case *window:
		d.win = r
	case *pixmap:
		d.pm = r
	default:
		return bad(proto.BadDrawable, uint32(q.Drawable))
	}

	if q.Level > proto.DamageReportLevelNonEmpty {
		return bad(proto.BadValue, uint32(q.Level))
	}

	if d.pm != nil {
		d.pm.refs++
	}

	s.damages = append(s.damages, d)
	s.res[uint32(q.Damage)] = d

	if d.win != nil {
		s.record(d, d.win.whole.translate(-d.win.ox, -d.win.oy))
	}

	return nil
}

func (c *client) DamageDestroy(q *proto.DamageDestroyRequest) error {
	if _, err := c.s.damageOf(q.Damage); err != nil {
		return err
	}

	c.s.drop(uint32(q.Damage))

	return nil
}

func (c *client) DamageSubtract(q *proto.DamageSubtractRequest) error {
	s := c.s

	d, err := s.damageOf(q.Damage)
	if err != nil {
		return err
	}

	var repair, parts *fixRegion

	if q.Repair != proto.XFixesRegionNone {
		if repair, err = s.fixRegion(q.Repair); err != nil {
			return err
		}
	}

	if q.Parts != proto.XFixesRegionNone {
		if parts, err = s.fixRegion(q.Parts); err != nil {
			return err
		}
	}

	if d.level == proto.DamageReportLevelRawRectangles {
		return nil
	}

	if repair == nil {
		if parts != nil {
			parts.region = d.area
		}

		d.area = region{}

		return nil
	}

	if parts != nil {
		parts.region = d.area.intersect(repair.region)
	}

	if d.area = d.area.subtract(repair.region); d.area.empty() {
		return nil
	}

	switch d.level {
	case proto.DamageReportLevelDeltaRectangles:
		s.tell(d, d.area.rects())
	case proto.DamageReportLevelBoundingBox:
		s.tell(d, []rect{d.area.bounds()})
	case proto.DamageReportLevelNonEmpty:
		s.tell(d, nil)
	}

	return nil
}

func (c *client) DamageAdd(q *proto.DamageAddRequest) error {
	s := c.s

	r, err := s.fixRegion(q.Region)
	if err != nil {
		return err
	}

	switch d := s.res[uint32(q.Drawable)].(type) {
	case *window:
		if d.cv != nil {
			s.harm(d.cv, r.translate(d.ox, d.oy))
		}
	case *pixmap:
		s.harm(&d.canvas, r.region)
	default:
		return bad(proto.BadDrawable, uint32(q.Drawable))
	}

	return nil
}
