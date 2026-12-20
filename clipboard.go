package iks

import (
	"encoding/binary"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	clipSlot  = maxClients - 2
	clipLimit = 64 << 20
	clipPairs = 16
)

type clipboard struct {
	s      *Server
	c      *client
	window proto.Window
	text   string
	time   proto.Timestamp
	target proto.Atom
	asked  bool
	incr   bool
	data   []byte
	out    []string
	wake   chan struct{}

	selection, property, utf8, targets, timestamp, multiple, incrType, pair, plain, plainUTF8, textAtom proto.Atom
}

func (s *Server) startClipboard() {
	cb := &clipboard{s: s, wake: make(chan struct{}, 1)}
	cb.c = s.internal(clipSlot, cb.handle, func(ev proto.Event) bool {
		_, ok := ev.(*proto.SelectionNotifyEvent)
		return ok
	})
	cb.window = proto.Window(cb.c.base | 1)

	cb.selection, cb.property, cb.utf8 = s.intern("CLIPBOARD"), s.intern("IKS_CLIPBOARD"), s.intern("UTF8_STRING")
	cb.targets, cb.timestamp, cb.multiple = s.intern("TARGETS"), s.intern("TIMESTAMP"), s.intern("MULTIPLE")
	cb.incrType, cb.pair, cb.textAtom = s.intern("INCR"), s.intern("ATOM_PAIR"), s.intern("TEXT")
	cb.plain, cb.plainUTF8 = s.intern("text/plain"), s.intern("text/plain;charset=utf-8")

	s.clip = cb
	cb.create()

	if s.cfg.Clipboard != nil {
		go cb.deliver()
	}
}

func (cb *clipboard) create() {
	if cb.s.res[uint32(cb.window)] != nil {
		return
	}

	cb.c.CreateWindow(&proto.CreateWindowRequest{
		Wid: cb.window, Parent: rootID, X: -1, Y: -1, Width: 1, Height: 1, Class: proto.WindowClassInputOnly,
		ValueMask: proto.CWOverrideRedirect | proto.CWEventMask, OverrideRedirect: 1, EventMask: proto.EventMaskPropertyChange,
	})
}

func (cb *clipboard) deliver() {
	s := cb.s

	for range cb.wake {
		s.mu.Lock()
		out := cb.out
		cb.out = nil
		s.mu.Unlock()

		for _, text := range out {
			s.cfg.Clipboard(text)
		}
	}
}

func (s *Server) SetClipboard(text string) {
	s.locked("SetClipboard", func() { s.setClipboard(text) })
}

func (s *Server) setClipboard(text string) {
	if s.closed {
		return
	}

	if s.clip == nil {
		s.startClipboard()
	}

	cb := s.clip
	cb.create()
	cb.text, cb.time = text, s.now()
	cb.c.SetSelectionOwner(&proto.SetSelectionOwnerRequest{Owner: cb.window, Selection: cb.selection, Time: cb.time})
	s.settle()
}

func (cb *clipboard) owned(selection proto.Atom, sel *selection) {
	if cb.s.cfg.Clipboard == nil || selection != cb.selection || sel.client == nil || sel.client == cb.c {
		return
	}

	cb.request(cb.utf8)
}

func (cb *clipboard) request(target proto.Atom) {
	cb.target, cb.asked, cb.incr, cb.data = target, true, false, nil
	cb.create()
	cb.c.DeleteProperty(&proto.DeletePropertyRequest{Window: cb.window, Property: cb.property})
	cb.c.ConvertSelection(&proto.ConvertSelectionRequest{
		Requestor: cb.window, Selection: cb.selection, Target: target, Property: cb.property, Time: cb.s.now(),
	})
}

func (cb *clipboard) handle(ev proto.Event) {
	switch ev := ev.(type) {
	case *proto.SelectionRequestEvent:
		cb.serve(ev)
	case *proto.SelectionNotifyEvent:
		switch {
		case !cb.asked || cb.incr || ev.Requestor != cb.window || ev.Selection != cb.selection || ev.Target != cb.target:
		case ev.Property == cb.property:
			cb.read()
		case ev.Target == cb.utf8:
			cb.request(proto.AtomSTRING)
		default:
			cb.asked = false
		}
	case *proto.PropertyNotifyEvent:
		if cb.incr && ev.Window == cb.window && ev.Atom == cb.property && ev.State == proto.PropertyNewValue {
			cb.read()
		}
	}
}

func (cb *clipboard) read() {
	reply, err := cb.c.GetProperty(&proto.GetPropertyRequest{
		Delete: true, Window: cb.window, Property: cb.property, Type: proto.GetPropertyTypeAny, LongLength: clipLimit / 4,
	})

	switch {
	case err != nil || reply.BytesAfter != 0:
		cb.asked, cb.incr, cb.data = false, false, nil
	case reply.Type == cb.incrType && !cb.incr:
		cb.incr = true
	case reply.Format != 8:
		cb.asked, cb.incr, cb.data = false, false, nil
	case !cb.incr:
		cb.finish(reply.Value)
	case len(reply.Value) == 0:
		cb.finish(cb.data)
	case len(cb.data)+len(reply.Value) > clipLimit:
		cb.asked, cb.incr, cb.data = false, false, nil
	default:
		cb.data = append(cb.data, reply.Value...)
	}
}

func (cb *clipboard) finish(data []byte) {
	text := string(data)

	if cb.target == proto.AtomSTRING {
		wide := make([]byte, 0, len(data))
		for _, b := range data {
			wide = utf8.AppendRune(wide, rune(b))
		}

		text = string(wide)
	}

	text = strings.TrimRight(strings.ToValidUTF8(text, string(utf8.RuneError)), "\x00")
	cb.asked, cb.incr, cb.data = false, false, nil

	if cb.s.closed || cb.s.cfg.Clipboard == nil {
		return
	}

	cb.out = append(cb.out[:0], text)

	select {
	case cb.wake <- struct{}{}:
	default:
	}
}

func (cb *clipboard) latin1() []byte {
	out := make([]byte, 0, len(cb.text))

	for _, r := range cb.text {
		if r > 0xff {
			r = '?'
		}

		out = append(out, byte(r))
	}

	return out
}

func (cb *clipboard) convert(requestor proto.Window, target, property proto.Atom) bool {
	put := func(typ proto.Atom, format uint8, data []byte) bool {
		return cb.c.ChangeProperty(&proto.ChangePropertyRequest{
			Window: requestor, Property: property, Type: typ, Format: format, DataLen: uint32(len(data) / int(format/8)), Data: data,
		}) == nil
	}

	switch target {
	case cb.targets:
		var data []byte
		for _, a := range []proto.Atom{cb.targets, cb.timestamp, cb.multiple, cb.utf8, cb.plainUTF8, cb.textAtom, proto.AtomSTRING, cb.plain} {
			data = binary.LittleEndian.AppendUint32(data, uint32(a))
		}

		return put(proto.AtomATOM, 32, data)
	case cb.timestamp:
		return put(proto.AtomINTEGER, 32, binary.LittleEndian.AppendUint32(nil, uint32(cb.time)))
	case cb.utf8, cb.plainUTF8:
		return put(target, 8, []byte(cb.text))
	case cb.textAtom:
		return put(cb.utf8, 8, []byte(cb.text))
	case proto.AtomSTRING, cb.plain:
		return put(target, 8, cb.latin1())
	}

	return false
}

func (cb *clipboard) serve(ev *proto.SelectionRequestEvent) {
	note := &proto.SelectionNotifyEvent{Time: ev.Time, Requestor: ev.Requestor, Selection: ev.Selection, Target: ev.Target}

	property := ev.Property
	if property == proto.AtomNone {
		property = ev.Target
	}

	switch {
	case ev.Selection != cb.selection || ev.Owner != cb.window:
	case ev.Target == cb.multiple && ev.Property != proto.AtomNone:
		if cb.many(ev.Requestor, property) {
			note.Property = property
		}
	case cb.convert(ev.Requestor, ev.Target, property):
		note.Property = property
	}

	w := proto.NewWriter(binary.LittleEndian)
	note.Encode(w, 0)

	q := &proto.SendEventRequest{Destination: ev.Requestor}
	copy(q.Event[:], w.B)
	cb.c.SendEvent(q)
}

func (cb *clipboard) many(requestor proto.Window, property proto.Atom) bool {
	reply, err := cb.c.GetProperty(&proto.GetPropertyRequest{Window: requestor, Property: property, Type: cb.pair, LongLength: 2 * clipPairs})
	if err != nil || reply.Format != 32 || reply.Type != cb.pair || len(reply.Value)%8 != 0 || reply.BytesAfter != 0 {
		return false
	}

	pairs := slices.Clone(reply.Value)

	for i := 0; i < len(pairs); i += 8 {
		target, to := proto.Atom(binary.LittleEndian.Uint32(pairs[i:])), proto.Atom(binary.LittleEndian.Uint32(pairs[i+4:]))

		if to == proto.AtomNone || target == cb.multiple || !cb.convert(requestor, target, to) {
			binary.LittleEndian.PutUint32(pairs[i+4:], proto.AtomNone)
		}
	}

	return cb.c.ChangeProperty(&proto.ChangePropertyRequest{
		Window: requestor, Property: property, Type: cb.pair, Format: 32, DataLen: uint32(len(pairs) / 4), Data: pairs,
	}) == nil
}
