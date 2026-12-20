package iks

import (
	"errors"
	"io"
	"net"
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	outputLimit = 1 << 20
	maxPending  = 64 << 20
	readChunk   = 64 << 10
)

type client struct {
	s             *Server
	conn          net.Conn
	order         proto.Order
	base          uint32
	seq           uint32
	big           bool
	w             *proto.Writer
	wake          chan struct{}
	room          chan struct{}
	done          chan struct{}
	gone          bool
	retained      bool
	await         *syncAwait
	asleep        bool
	impervious    bool
	priority      int32
	closeDown     uint8
	saveSet       []saved
	fixesVersion  uint32
	xiVersion     uint32
	xkb           bool
	xkbMasks      [xkbEvents]uint32
	xkbFlags      uint32
	xkbAuto       uint32
	xkbAutoValues uint32
	local         *local
}

type local struct {
	queue  []proto.Event
	busy   bool
	handle func(proto.Event)
	accept func(proto.Event) bool
}

func (l *local) drain() {
	if l.busy {
		return
	}

	l.busy = true

	for len(l.queue) > 0 {
		ev := l.queue[0]
		l.queue = l.queue[1:]
		l.handle(ev)
	}

	l.busy = false
}

func (l *local) pending() bool {
	return len(l.queue) > 0 && !l.busy
}

func bad(code uint8, value uint32) error {
	return &proto.Error{Code: code, Bad: value}
}

func (c *client) flush() {
	if c.gone {
		return
	}

	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *client) hangup() {
	go c.conn.Close()
}

func (c *client) send(ev proto.Event) {
	if c.gone {
		return
	}

	if c.local != nil {
		c.local.queue = append(c.local.queue, ev)
		return
	}

	if len(c.w.B) > maxPending {
		c.hangup()
		return
	}

	ev.Encode(c.w, uint16(c.seq))
	c.flush()
}

func (c *client) write(conn net.Conn) {
	defer close(c.done)

	var spare []byte

	for range c.wake {
		c.s.mu.Lock()
		buf := c.w.B
		c.w.B = spare[:0]
		c.s.mu.Unlock()

		if len(buf) > 0 {
			if _, err := conn.Write(buf); err != nil {
				conn.Close()
				return
			}
		}

		select {
		case c.room <- struct{}{}:
		default:
		}

		spare = buf
		if cap(spare) > outputLimit {
			spare = nil
		}
	}
}

func (c *client) read() error {
	head := make([]byte, 4)
	r := proto.NewReader(c.order, nil)

	var body []byte

	for {
		if _, err := io.ReadFull(c.conn, head); err != nil {
			return err
		}

		opcode, data := head[0], head[1]
		size := int(c.order.Uint16(head[2:]))*4 - 4

		if size < 0 {
			if !c.big {
				return c.fatal(opcode)
			}

			if _, err := io.ReadFull(c.conn, head); err != nil {
				return err
			}

			words := c.order.Uint32(head)
			if words < 2 || words > maxBigRequest {
				return c.fatal(opcode)
			}

			size = int(words)*4 - 8
		}

		if cap(body) > outputLimit {
			body = nil
		}

		body = body[:0]

		for len(body) < size {
			n := min(size-len(body), readChunk)
			body = slices.Grow(body, n)[:len(body)+n]

			if _, err := io.ReadFull(c.conn, body[len(body)-n:]); err != nil {
				return err
			}
		}

		r.Reset(body)

		s := c.s
		s.mu.Lock()

		for (s.grabber != nil && s.grabber != c && !c.impervious || c.await != nil || c.asleep) && !c.gone {
			s.grab.Wait()
		}

		if c.gone {
			s.mu.Unlock()
			return io.EOF
		}

		c.seq++

		var err error

		fault := s.try(requestName(opcode, data), func() {
			if opcode >= 128 {
				err = c.extension(opcode, data, r)
			} else {
				err = proto.Dispatch(c, opcode, data, r, c.w, uint16(c.seq))
			}

			if err == nil && s.work > maxWork {
				err = bad(proto.BadAlloc, 0)
			}

			if err != nil {
				e, ok := err.(*proto.Error)
				if !ok {
					e = &proto.Error{Code: proto.BadImplementation}
				}

				minor := uint16(0)
				if opcode >= 128 {
					minor = uint16(data)
				}

				e.Encode(c.w, uint16(c.seq), opcode, minor)
			}

			s.settle()
			s.refreshCursor()
		})

		if s.cfg.Trace != nil {
			s.cfg.Trace(int(c.base>>idShift), requestName(opcode, data), errors.Join(err, fault))
		}

		if fault != nil {
			s.mu.Unlock()
			s.faulted(fault)

			return fault
		}

		c.flush()

		for len(c.w.B) > outputLimit && !c.gone {
			s.mu.Unlock()

			select {
			case <-c.room:
			case <-c.done:
				return io.EOF
			}

			s.mu.Lock()
		}

		s.mu.Unlock()
	}
}

func (c *client) fatal(opcode uint8) error {
	c.s.mu.Lock()
	c.seq++
	proto.ErrLength.Encode(c.w, uint16(c.seq), opcode, 0)
	c.flush()
	c.s.mu.Unlock()

	return errors.New("iks: request with an invalid length")
}

func (c *client) owns(id uint32) bool {
	return id&^idMask == c.base
}

func (c *client) fresh(id uint32) error {
	if !c.owns(id) || c.s.res[id] != nil {
		return bad(proto.BadIDChoice, id)
	}

	return nil
}

const (
	opBigRequests = 128
)

func (c *client) NoOperation(q *proto.NoOperationRequest) error { return nil }

func (c *client) GrabServer(q *proto.GrabServerRequest) error {
	c.s.grabber = c
	return nil
}

func (c *client) UngrabServer(q *proto.UngrabServerRequest) error {
	if c.s.grabber == c {
		c.s.grabber = nil
		c.s.grab.Broadcast()
	}

	return nil
}

func (c *client) SetCloseDownMode(q *proto.SetCloseDownModeRequest) error {
	if q.Mode > proto.CloseDownRetainTemporary {
		return bad(proto.BadValue, uint32(q.Mode))
	}

	c.closeDown = q.Mode

	return nil
}

func (c *client) KillClient(q *proto.KillClientRequest) error {
	s := c.s

	if q.Resource == proto.KillAllTemporary {
		for _, o := range s.clients {
			if o != nil && o.retained && o.closeDown == proto.CloseDownRetainTemporary {
				s.release(o)
			}
		}

		return nil
	}

	o := s.owner(q.Resource)
	if o == nil || q.Resource>>idShift >= maxClients || s.res[q.Resource] == nil {
		return bad(proto.BadValue, q.Resource)
	}

	if o.local != nil {
		return nil
	}

	if o.retained {
		s.release(o)
		return nil
	}

	s.remove(o)
	o.hangup()

	return nil
}

func (c *client) GetScreenSaver(q *proto.GetScreenSaverRequest) (*proto.GetScreenSaverReply, error) {
	reply := c.s.saver
	return &reply, nil
}

func (c *client) SetScreenSaver(q *proto.SetScreenSaverRequest) error {
	if q.Timeout < -1 {
		return bad(proto.BadValue, uint32(q.Timeout))
	}

	if q.Interval < -1 {
		return bad(proto.BadValue, uint32(q.Interval))
	}

	if q.PreferBlanking > proto.BlankingDefault {
		return bad(proto.BadValue, uint32(q.PreferBlanking))
	}

	if q.AllowExposures > proto.ExposuresDefault {
		return bad(proto.BadValue, uint32(q.AllowExposures))
	}

	saver := &c.s.saver
	saver.Timeout, saver.Interval = uint16(max(q.Timeout, 0)), uint16(max(q.Interval, 0))
	saver.PreferBlanking, saver.AllowExposures = q.PreferBlanking&1, q.AllowExposures&1
	c.s.saverArm()

	return nil
}

func (c *client) ListHosts(q *proto.ListHostsRequest) (*proto.ListHostsReply, error) {
	return &proto.ListHostsReply{Mode: proto.AccessControlEnable}, nil
}

func (c *client) ChangeHosts(q *proto.ChangeHostsRequest) error {
	return bad(proto.BadAccess, 0)
}

func (c *client) SetAccessControl(q *proto.SetAccessControlRequest) error {
	return bad(proto.BadAccess, 0)
}

func (c *client) GetFontPath(q *proto.GetFontPathRequest) (*proto.GetFontPathReply, error) {
	return &proto.GetFontPathReply{Path: []proto.Str{{Name: builtinFonts}}}, nil
}
