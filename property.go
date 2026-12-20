package iks

import (
	"encoding/binary"
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

type property struct {
	name   proto.Atom
	typ    proto.Atom
	format uint8
	data   []byte
}

func swapUnits(data []byte, format uint8) {
	switch format {
	case 16:
		for i := 0; i+1 < len(data); i += 2 {
			data[i], data[i+1] = data[i+1], data[i]
		}
	case 32:
		for i := 0; i+3 < len(data); i += 4 {
			data[i], data[i+1], data[i+2], data[i+3] = data[i+3], data[i+2], data[i+1], data[i]
		}
	}
}

func (w *window) property(name proto.Atom) *property {
	for _, p := range w.props {
		if p.name == name {
			return p
		}
	}

	return nil
}

func (s *Server) propertyNotify(w *window, name proto.Atom, state uint8) {
	w.send(proto.EventMaskPropertyChange, &proto.PropertyNotifyEvent{Window: w.id, Atom: name, Time: s.now(), State: state})
}

func (s *Server) deleteProperty(w *window, name proto.Atom) {
	if p := w.property(name); p != nil {
		w.props = slices.DeleteFunc(w.props, func(o *property) bool { return o == p })
		s.propBytes -= int64(len(p.data))
		s.propertyNotify(w, name, proto.PropertyDelete)
	}
}

func (c *client) ChangeProperty(q *proto.ChangePropertyRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	if err := s.atom(q.Property); err != nil {
		return err
	}

	if err := s.atom(q.Type); err != nil {
		return err
	}

	if q.Format != 8 && q.Format != 16 && q.Format != 32 {
		return bad(proto.BadValue, uint32(q.Format))
	}

	if q.Mode > proto.PropModeAppend {
		return bad(proto.BadValue, uint32(q.Mode))
	}

	data := slices.Clone(q.Data)
	if c.order == proto.Order(binary.BigEndian) {
		swapUnits(data, q.Format)
	}

	p := w.property(q.Property)

	grow := int64(len(data))
	if p != nil && q.Mode == proto.PropModeReplace {
		grow -= int64(len(p.data))
	}

	if p != nil && q.Mode != proto.PropModeReplace && (p.typ != q.Type || p.format != q.Format) {
		return bad(proto.BadMatch, 0)
	}

	if s.propBytes+grow > maxProperties {
		return bad(proto.BadAlloc, 0)
	}

	s.propBytes += grow

	switch {
	case p == nil:
		w.props = append(w.props, &property{name: q.Property, typ: q.Type, format: q.Format, data: data})
	case q.Mode == proto.PropModeReplace:
		p.typ, p.format, p.data = q.Type, q.Format, data
	case q.Mode == proto.PropModeAppend:
		p.data = append(p.data, data...)
	default:
		p.data = append(data, p.data...)
	}

	s.propertyNotify(w, q.Property, proto.PropertyNewValue)

	return nil
}

func (c *client) DeleteProperty(q *proto.DeletePropertyRequest) error {
	w, err := c.s.window(q.Window)
	if err != nil {
		return err
	}

	if err := c.s.atom(q.Property); err != nil {
		return err
	}

	c.s.deleteProperty(w, q.Property)

	return nil
}

func (c *client) GetProperty(q *proto.GetPropertyRequest) (*proto.GetPropertyReply, error) {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return nil, err
	}

	if err := s.atom(q.Property); err != nil {
		return nil, err
	}

	if q.Type != proto.GetPropertyTypeAny {
		if err := s.atom(q.Type); err != nil {
			return nil, err
		}
	}

	p := w.property(q.Property)
	if p == nil {
		return &proto.GetPropertyReply{}, nil
	}

	if q.Type != proto.GetPropertyTypeAny && q.Type != p.typ {
		return &proto.GetPropertyReply{Format: p.format, Type: p.typ, BytesAfter: uint32(len(p.data))}, nil
	}

	total := uint64(len(p.data))
	offset := 4 * uint64(q.LongOffset)

	if offset > total {
		return nil, bad(proto.BadValue, q.LongOffset)
	}

	length := min(total-offset, 4*uint64(q.LongLength))
	after := total - offset - length

	value := p.data[offset : offset+length]
	if c.order == proto.Order(binary.BigEndian) {
		value = slices.Clone(value)
		swapUnits(value, p.format)
	}

	reply := &proto.GetPropertyReply{Format: p.format, Type: p.typ, BytesAfter: uint32(after), ValueLen: uint32(length) / uint32(p.format/8), Value: value}

	if q.Delete && after == 0 {
		s.deleteProperty(w, q.Property)
	}

	return reply, nil
}

func (c *client) ListProperties(q *proto.ListPropertiesRequest) (*proto.ListPropertiesReply, error) {
	w, err := c.s.window(q.Window)
	if err != nil {
		return nil, err
	}

	reply := &proto.ListPropertiesReply{}
	for _, p := range w.props {
		reply.Atoms = append(reply.Atoms, p.name)
	}

	return reply, nil
}

func (c *client) RotateProperties(q *proto.RotatePropertiesRequest) error {
	s := c.s

	w, err := s.window(q.Window)
	if err != nil {
		return err
	}

	n := len(q.Atoms)
	props := make([]*property, n)

	byName := make(map[proto.Atom]*property, len(w.props))
	for _, p := range w.props {
		byName[p.name] = p
	}

	for i, name := range q.Atoms {
		if err := s.atom(name); err != nil {
			return err
		}

		if props[i] = byName[name]; props[i] == nil {
			return bad(proto.BadMatch, 0)
		}

		delete(byName, name)
	}

	if n == 0 {
		return nil
	}

	delta := (int(q.Delta)%n + n) % n
	if delta == 0 {
		return nil
	}

	values := make([]property, n)
	for i, p := range props {
		values[i] = *p
	}

	for i := range n {
		p := props[(i+delta)%n]
		p.typ, p.format, p.data = values[i].typ, values[i].format, values[i].data
	}

	for _, name := range q.Atoms {
		s.propertyNotify(w, name, proto.PropertyNewValue)
	}

	return nil
}
