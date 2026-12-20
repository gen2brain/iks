package iks

import (
	"github.com/gen2brain/iks/internal/proto"
)

type selection struct {
	owner  *window
	client *client
	time   uint64
}

type focus struct {
	window   proto.Window
	revertTo uint8
	time     uint64
}

func (c *client) SetSelectionOwner(q *proto.SetSelectionOwnerRequest) error {
	s := c.s

	var owner *window

	if q.Owner != proto.WindowNone {
		w, err := s.window(q.Owner)
		if err != nil {
			return err
		}

		owner = w
	}

	if err := s.atom(q.Selection); err != nil {
		return err
	}

	when := s.stamp(q.Time)

	sel := s.sels[q.Selection]
	if sel == nil {
		sel = &selection{}
		s.sels[q.Selection] = sel
	}

	if when > s.ticks() || when < sel.time {
		return nil
	}

	if sel.client != nil && (sel.client != c || owner == nil) {
		sel.client.send(&proto.SelectionClearEvent{Time: proto.Timestamp(when), Owner: sel.owner.id, Selection: q.Selection})
	}

	sel.time, sel.owner, sel.client = when, owner, c
	if owner == nil {
		sel.client = nil
	}

	s.selectionNotify(q.Selection, sel, proto.XFixesSelectionEventSetSelectionOwner)

	return nil
}

func (c *client) GetSelectionOwner(q *proto.GetSelectionOwnerRequest) (*proto.GetSelectionOwnerReply, error) {
	if err := c.s.atom(q.Selection); err != nil {
		return nil, err
	}

	if sel := c.s.sels[q.Selection]; sel != nil && sel.owner != nil {
		return &proto.GetSelectionOwnerReply{Owner: sel.owner.id}, nil
	}

	return &proto.GetSelectionOwnerReply{}, nil
}

func (c *client) ConvertSelection(q *proto.ConvertSelectionRequest) error {
	s := c.s

	if _, err := s.window(q.Requestor); err != nil {
		return err
	}

	if err := s.atom(q.Selection); err != nil {
		return err
	}

	if err := s.atom(q.Target); err != nil {
		return err
	}

	if q.Property != proto.AtomNone {
		if err := s.atom(q.Property); err != nil {
			return err
		}
	}

	if sel := s.sels[q.Selection]; sel != nil && sel.client != nil {
		sel.client.send(&proto.SelectionRequestEvent{
			Time: q.Time, Owner: sel.owner.id, Requestor: q.Requestor, Selection: q.Selection, Target: q.Target, Property: q.Property,
		})

		return nil
	}

	c.send(&proto.SelectionNotifyEvent{Time: q.Time, Requestor: q.Requestor, Selection: q.Selection, Target: q.Target})

	return nil
}

func (s *Server) revertFocus() {
	if s.focus.window <= proto.InputFocusPointerRoot {
		return
	}

	w, _ := s.res[uint32(s.focus.window)].(*window)
	if w != nil && w.viewable() {
		return
	}

	switch s.focus.revertTo {
	case proto.InputFocusParent:
		for w != nil && !w.viewable() {
			w = w.parent
		}

		if w != nil {
			s.setFocus(w.id, proto.InputFocusNone, s.focus.time)
			return
		}

		s.setFocus(proto.InputFocusPointerRoot, s.focus.revertTo, s.focus.time)
	case proto.InputFocusPointerRoot:
		s.setFocus(proto.InputFocusPointerRoot, s.focus.revertTo, s.focus.time)
	default:
		s.setFocus(proto.InputFocusNone, s.focus.revertTo, s.focus.time)
	}
}

func (c *client) SetInputFocus(q *proto.SetInputFocusRequest) error {
	s := c.s

	if q.RevertTo > proto.InputFocusParent {
		return bad(proto.BadValue, uint32(q.RevertTo))
	}

	if q.Focus > proto.InputFocusPointerRoot {
		w, err := s.window(q.Focus)
		if err != nil {
			return err
		}

		if !w.viewable() {
			return bad(proto.BadMatch, 0)
		}
	}

	when := s.stamp(q.Time)
	if when > s.ticks() || when < s.focus.time {
		return nil
	}

	s.setFocus(q.Focus, q.RevertTo, when)

	return nil
}

func (c *client) GetInputFocus(q *proto.GetInputFocusRequest) (*proto.GetInputFocusReply, error) {
	return &proto.GetInputFocusReply{RevertTo: c.s.focus.revertTo, Focus: c.s.focus.window}, nil
}

func sendable(code uint8) proto.Event {
	for _, create := range []func(uint8) proto.Event{proto.NewEvent, proto.NewShapeEvent, proto.NewXFixesEvent, proto.NewInputEvent} {
		if ev := create(code); ev != nil {
			return ev
		}
	}

	return nil
}

func (c *client) SendEvent(q *proto.SendEventRequest) error {
	s := c.s

	ev := sendable(q.Event[0] & 0x7f)
	if ev == nil {
		return bad(proto.BadValue, uint32(q.Event[0]))
	}

	if q.EventMask&^allEventMasks != 0 {
		return bad(proto.BadValue, q.EventMask)
	}

	if m, ok := ev.(*proto.ClientMessageEvent); ok {
		m.Decode(proto.NewReader(c.order, q.Event[:]))

		if m.Format != 8 && m.Format != 16 && m.Format != 32 {
			return bad(proto.BadValue, uint32(m.Format))
		}
	}

	var dest, stop *window

	switch q.Destination {
	case proto.SendEventDestPointerWindow:
		dest = s.pointerWindow()
	case proto.SendEventDestItemFocus:
		switch s.focus.window {
		case proto.InputFocusNone:
			return nil
		case proto.InputFocusPointerRoot:
			dest = s.pointerWindow()
		default:
			dest, _ = s.res[uint32(s.focus.window)].(*window)
			stop = dest

			if p := s.pointerWindow(); dest != nil && p.inferior(dest) {
				dest = p
			}
		}

		if dest == nil {
			return nil
		}
	default:
		w, err := s.window(q.Destination)
		if err != nil {
			return err
		}

		dest = w
	}

	ev.Decode(proto.NewReader(c.order, q.Event[:]))

	deliver := func(o *client) {
		if o == nil || o.gone {
			return
		}

		if o.local != nil {
			m, ok := ev.(*proto.ClientMessageEvent)

			switch {
			case !o.local.accept(ev):
			case ok:
				message := *m

				if c.order != o.order {
					swapUnits(message.Data[:], m.Format)
				}

				o.send(&message)
			default:
				o.send(ev)
			}

			return
		}

		if len(o.w.B) > maxPending {
			o.conn.Close()
			return
		}

		start := len(o.w.B)

		if o.order == c.order {
			o.w.Bytes(q.Event[:])

			if ev.Code() != proto.EvKeymapNotify {
				o.order.PutUint16(o.w.B[start+2:], uint16(o.seq))
			}
		} else {
			out := ev

			if m, ok := ev.(*proto.ClientMessageEvent); ok {
				swapped := *m
				swapUnits(swapped.Data[:], m.Format)
				out = &swapped
			}

			out.Encode(o.w, uint16(o.seq))
		}

		o.w.B[start] |= 0x80
		o.flush()
	}

	if q.EventMask == 0 {
		if dest.parent != nil {
			deliver(s.owner(uint32(dest.id)))
		}

		return nil
	}

	mask := q.EventMask

	for w := dest; w != nil && mask != 0; w = w.parent {
		sent := false

		for _, sel := range w.selects {
			if sel.mask&mask != 0 {
				deliver(sel.c)
				sent = true
			}
		}

		if sent || !q.Propagate || w == stop {
			break
		}

		mask &^= w.attr.doNotPropagate
	}

	return nil
}
