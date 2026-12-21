package iks

import (
	"slices"
	"time"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	presentRate    = 60
	presentOptions = proto.PresentOptionAsync | proto.PresentOptionCopy | proto.PresentOptionUST | proto.PresentOptionSuboptimal
	presentEvents  = proto.PresentEventMaskConfigureNotify | proto.PresentEventMaskCompleteNotify | proto.PresentEventMaskIdleNotify | proto.PresentEventMaskRedirectNotify
	maxPresents    = 1024
	maxPresentWait = 3600
)

type presentEvent struct {
	id   proto.PresentEvent
	c    *client
	win  *window
	mask uint32
}

type presentNote struct {
	win    *window
	serial uint32
}

type presentJob struct {
	win     *window
	pm      *pixmap
	pixmap  proto.Pixmap
	serial  uint32
	clipped bool
	update  region
	x, y    int
	wait    *syncFence
	idle    *syncFence
	fence   proto.SyncFence
	target  uint64
	skipped bool
	notes   []presentNote
}

type presentState struct {
	events []*presentEvent
	jobs   []*presentJob
	timer  *time.Timer
	due    uint64
}

func (s *Server) ust() uint64 {
	return uint64(max(time.Since(s.start).Microseconds(), 1))
}

func (s *Server) msc() uint64 {
	return s.ust() * presentRate / 1000000
}

func presentTarget(target, now, divisor, remainder uint64, options uint32) uint64 {
	if target > now {
		return target
	}

	synced := options&proto.PresentOptionAsync == 0

	if divisor == 0 {
		if synced {
			return now + 1
		}

		return now
	}

	target = now - now%divisor + remainder
	if target > now {
		return target
	}

	if synced || target < now {
		target += divisor
	}

	return target
}

func (s *Server) destroyPresentEvent(e *presentEvent) {
	s.pres.events = slices.DeleteFunc(s.pres.events, func(o *presentEvent) bool { return o == e })
}

func (s *Server) unpresent(w *window) {
	for _, e := range slices.Clone(s.pres.events) {
		if e.win == w {
			s.drop(uint32(e.id))
		}
	}

	s.pres.jobs = slices.DeleteFunc(s.pres.jobs, func(j *presentJob) bool {
		j.notes = slices.DeleteFunc(j.notes, func(n presentNote) bool { return n.win == w })

		if j.win == w {
			s.presentIdle(j)
		}

		return j.win == w
	})
}

func (s *Server) presentSend(w *window, mask uint32, make func(event proto.PresentEvent) proto.Event) {
	for _, e := range s.pres.events {
		if e.win == w && e.mask&mask != 0 {
			e.c.send(make(e.id))
		}
	}
}

func (s *Server) presentConfigure(w *window) {
	s.presentSend(w, proto.PresentEventMaskConfigureNotify, func(event proto.PresentEvent) proto.Event {
		return &proto.PresentConfigureNotifyEvent{
			Event: event, Window: w.id, X: w.x, Y: w.y, Width: w.width, Height: w.height,
			PixmapWidth: w.width, PixmapHeight: w.height,
		}
	})
}

func (s *Server) presentIdle(j *presentJob) {
	if j.pm == nil {
		return
	}

	if j.idle != nil && !j.idle.gone {
		s.triggerFence(j.idle)
	}

	s.presentSend(j.win, proto.PresentEventMaskIdleNotify, func(event proto.PresentEvent) proto.Event {
		return &proto.PresentIdleNotifyEvent{Event: event, Window: j.win.id, Serial: j.serial, Pixmap: j.pixmap, IdleFence: j.fence}
	})

	s.unref(j.pm)
	j.pm = nil
}

func (s *Server) presentComplete(w *window, kind, mode uint8, serial uint32, ust, msc uint64) {
	s.presentSend(w, proto.PresentEventMaskCompleteNotify, func(event proto.PresentEvent) proto.Event {
		return &proto.PresentCompleteNotifyEvent{KindField: kind, Mode: mode, Event: event, Window: w.id, Serial: serial, Ust: ust, Msc: msc}
	})
}

func (s *Server) presentExecute(j *presentJob, ust, msc uint64) {
	kind, mode := uint8(proto.PresentCompleteKindNotifyMSC), uint8(proto.PresentCompleteModeCopy)

	if j.pixmap != 0 {
		kind = proto.PresentCompleteKindPixmap
	}

	switch {
	case j.skipped:
		mode = proto.PresentCompleteModeSkip
	case j.pm != nil && j.win.class != proto.WindowClassInputOnly:
		w := j.win
		p := &painter{dst: s.canvas(w), clip: w.vis, ox: w.ox, oy: w.oy, function: proto.GXCopy, planes: depthMask(w.depth), depth: w.depth, s: s}

		if j.clipped {
			p.clip = p.clip.intersect(j.update.translate(w.ox+j.x, w.oy+j.y))
		}

		p.blit(j.pm.pix, j.pm.width, j.x, j.y, j.pm.width, j.pm.height)
	}

	s.presentComplete(j.win, kind, mode, j.serial, ust, msc)

	for _, n := range j.notes {
		s.presentComplete(n.win, kind, mode, n.serial, ust, msc)
	}

	s.presentIdle(j)
}

func (s *Server) presentRun() {
	st := &s.pres

	if len(st.jobs) == 0 {
		return
	}

	ust := s.ust()
	msc := ust * presentRate / 1000000

	var ready []*presentJob

	st.jobs = slices.DeleteFunc(st.jobs, func(j *presentJob) bool {
		if j.target > msc || j.wait != nil && !j.wait.triggered && !j.wait.gone {
			return false
		}

		ready = append(ready, j)

		return true
	})

	for _, j := range ready {
		s.presentExecute(j, ust, msc)
	}

	s.presentArm(msc)
}

func (s *Server) presentArm(msc uint64) {
	st := &s.pres

	if s.closed {
		return
	}

	next := uint64(0)

	for _, j := range st.jobs {
		if j.target > msc && (next == 0 || j.target < next) {
			next = j.target
		}
	}

	if next == 0 {
		return
	}

	if st.timer != nil {
		if st.due != 0 && st.due <= next {
			return
		}

		st.timer.Stop()
	}

	st.due = next

	wait := time.Duration(min(next-msc, presentRate*maxPresentWait)) * time.Second / presentRate

	st.timer = time.AfterFunc(wait, func() {
		s.locked("Present timer", func() {
			st.due = 0

			if s.closed {
				return
			}

			s.presentRun()
			s.settle()
		})
	})
}

func (c *client) PresentQueryVersion(q *proto.PresentQueryVersionRequest) (*proto.PresentQueryVersionReply, error) {
	reply := &proto.PresentQueryVersionReply{MajorVersion: 1, MinorVersion: 2}
	if reply.MajorVersion > q.MajorVersion || reply.MinorVersion > q.MinorVersion {
		reply.MajorVersion, reply.MinorVersion = q.MajorVersion, q.MinorVersion
	}

	return reply, nil
}

func (c *client) presentQueue(j *presentJob, target, divisor, remainder uint64, options uint32) error {
	s := c.s

	if divisor == 0 && remainder != 0 || divisor != 0 && remainder >= divisor {
		return bad(proto.BadValue, uint32(remainder))
	}

	if len(s.pres.jobs) >= maxPresents {
		return bad(proto.BadAlloc, 0)
	}

	j.target = presentTarget(target, s.msc(), divisor, remainder, options)

	if j.pm != nil {
		for _, o := range s.pres.jobs {
			if o.win == j.win && o.pm != nil && o.target == j.target {
				o.skipped = true
				s.presentIdle(o)
			}
		}

		j.pm.refs++
	}

	s.pres.jobs = append(s.pres.jobs, j)
	s.presentRun()

	return nil
}

func (c *client) PresentPixmap(q *proto.PresentPixmapRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	pm, err := s.pixmap(q.Pixmap)
	if err != nil {
		return err
	}

	if w.depth != pm.depth {
		return bad(proto.BadMatch, 0)
	}

	j := &presentJob{win: w, pm: pm, pixmap: q.Pixmap, serial: q.Serial, x: int(q.XOff), y: int(q.YOff), fence: q.IdleFence}

	if q.Valid != 0 {
		if _, err := s.fixRegion(q.Valid); err != nil {
			return err
		}
	}

	if q.Update != 0 {
		r, err := s.fixRegion(q.Update)
		if err != nil {
			return err
		}

		j.clipped, j.update = true, r.region
	}

	if q.TargetCrtc != 0 {
		if err := rrCrtc(q.TargetCrtc); err != nil {
			return err
		}
	}

	if q.WaitFence != 0 {
		if j.wait, err = s.fence(q.WaitFence); err != nil {
			return err
		}
	}

	if q.IdleFence != 0 {
		if j.idle, err = s.fence(q.IdleFence); err != nil {
			return err
		}
	}

	if q.Options&^presentOptions != 0 {
		return bad(proto.BadValue, q.Options)
	}

	for _, n := range q.Notifies {
		nw, err := s.window(n.Window)
		if err != nil {
			return err
		}

		j.notes = append(j.notes, presentNote{win: nw, serial: n.Serial})
	}

	return c.presentQueue(j, q.TargetMsc, q.Divisor, q.Remainder, q.Options)
}

func (c *client) PresentNotifyMSC(q *proto.PresentNotifyMSCRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	options := uint32(0)
	if q.Divisor == 0 {
		options = proto.PresentOptionAsync
	}

	return c.presentQueue(&presentJob{win: w, serial: q.Serial}, q.TargetMsc, q.Divisor, q.Remainder, options)
}

func (c *client) PresentSelectInput(q *proto.PresentSelectInputRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	if q.EventMask&^presentEvents != 0 {
		return bad(proto.BadValue, q.EventMask)
	}

	if e, ok := s.res[uint32(q.Eid)].(*presentEvent); ok {
		if e.win != w || e.c != c {
			return bad(proto.BadMatch, 0)
		}

		if q.EventMask == 0 {
			s.drop(uint32(q.Eid))
		} else {
			e.mask = q.EventMask
		}

		return nil
	}

	if q.EventMask == 0 {
		return nil
	}

	if err := c.fresh(uint32(q.Eid)); err != nil {
		return err
	}

	e := &presentEvent{id: q.Eid, c: c, win: w, mask: q.EventMask}
	s.res[uint32(q.Eid)] = e
	s.pres.events = append(s.pres.events, e)

	return nil
}

func (c *client) PresentQueryCapabilities(q *proto.PresentQueryCapabilitiesRequest) (*proto.PresentQueryCapabilitiesReply, error) {
	if _, ok := c.s.res[q.Target].(*window); !ok {
		if err := rrCrtc(proto.RandRCrtc(q.Target)); err != nil {
			return nil, err
		}
	}

	return &proto.PresentQueryCapabilitiesReply{}, nil
}
