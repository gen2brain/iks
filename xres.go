package iks

import (
	"cmp"
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

func resourceType(r any) string {
	switch r.(type) {
	case *window:
		return "WINDOW"
	case *pixmap:
		return "PIXMAP"
	case *gc:
		return "GC"
	case *font:
		return "FONT"
	case *cursor:
		return "CURSOR"
	case *colormap:
		return "COLORMAP"
	case *picture:
		return "PICTURE"
	case *glyphSet:
		return "GLYPHSET"
	case *fixRegion:
		return "XFixesRegion"
	case *damage:
		return "DamageExt"
	case *syncCounter:
		return "SyncCounter"
	case *syncAlarm:
		return "SyncAlarm"
	case *syncFence:
		return "SyncFence"
	}

	return "OTHER"
}

func resourceBytes(r any) (bytes, refs uint32) {
	switch r := r.(type) {
	case *window:
		if r.store != nil {
			return uint32(min(4*uint64(len(r.store.pix)), 1<<31)), 1
		}
	case *pixmap:
		return uint32(min(4*uint64(len(r.pix)), 1<<31)), uint32(r.refs)
	}

	return 0, 1
}

func (s *Server) resClient(xid uint32) (*client, error) {
	if c := s.owner(xid); c != nil && !c.gone {
		return c, nil
	}

	return nil, bad(proto.BadValue, xid)
}

func (c *client) ResQueryVersion(q *proto.ResQueryVersionRequest) (*proto.ResQueryVersionReply, error) {
	return &proto.ResQueryVersionReply{ServerMajor: 1, ServerMinor: 2}, nil
}

func (c *client) ResQueryClients(q *proto.ResQueryClientsRequest) (*proto.ResQueryClientsReply, error) {
	reply := &proto.ResQueryClientsReply{}

	for _, o := range c.s.clients {
		if o != nil && !o.gone {
			reply.Clients = append(reply.Clients, proto.ResClient{ResourceBase: o.base, ResourceMask: idMask})
		}
	}

	return reply, nil
}

func (c *client) ResQueryClientResources(q *proto.ResQueryClientResourcesRequest) (*proto.ResQueryClientResourcesReply, error) {
	s := c.s

	o, err := s.resClient(q.Xid)
	if err != nil {
		return nil, err
	}

	counts := map[string]uint32{}
	for _, id := range o.used() {
		counts[resourceType(s.res[id])]++
	}

	reply := &proto.ResQueryClientResourcesReply{}
	for name, n := range counts {
		reply.Types = append(reply.Types, proto.ResType{ResourceType: s.intern(name), Count: n})
	}

	slices.SortFunc(reply.Types, func(a, b proto.ResType) int { return cmp.Compare(a.ResourceType, b.ResourceType) })

	return reply, nil
}

func (c *client) ResQueryClientPixmapBytes(q *proto.ResQueryClientPixmapBytesRequest) (*proto.ResQueryClientPixmapBytesReply, error) {
	s := c.s

	o, err := s.resClient(q.Xid)
	if err != nil {
		return nil, err
	}

	total := uint64(0)

	for _, id := range o.used() {
		switch r := s.res[id].(type) {
		case *pixmap:
			total += uint64(4*len(r.pix)) / uint64(max(r.refs, 1))
		case *window:
			if r.store != nil {
				total += uint64(4*len(r.store.pix)) / uint64(max(r.store.refs, 1))
			}
		}
	}

	return &proto.ResQueryClientPixmapBytesReply{Bytes: uint32(total), BytesOverflow: uint32(total >> 32)}, nil
}

func (s *Server) resTargets(xid uint32) ([]*client, error) {
	if xid != 0 {
		o, err := s.resClient(xid)
		if err != nil {
			return nil, err
		}

		return []*client{o}, nil
	}

	var all []*client

	for _, o := range s.clients {
		if o != nil && !o.gone {
			all = append(all, o)
		}
	}

	return all, nil
}

func (c *client) ResQueryClientIds(q *proto.ResQueryClientIdsRequest) (*proto.ResQueryClientIdsReply, error) {
	reply := &proto.ResQueryClientIdsReply{}

	for _, spec := range q.Specs {
		if spec.Mask&^(proto.ResClientIdMaskClientXID|proto.ResClientIdMaskLocalClientPID) != 0 {
			return nil, bad(proto.BadValue, spec.Mask)
		}

		targets, err := c.s.resTargets(spec.Client)
		if err != nil {
			return nil, err
		}

		if spec.Mask != 0 && spec.Mask&proto.ResClientIdMaskClientXID == 0 {
			continue
		}

		for _, o := range targets {
			reply.Ids = append(reply.Ids, proto.ResClientIdValue{Spec: proto.ResClientIdSpec{Client: o.base, Mask: proto.ResClientIdMaskClientXID}})
		}
	}

	return reply, nil
}

func (c *client) ResQueryResourceBytes(q *proto.ResQueryResourceBytesRequest) (*proto.ResQueryResourceBytesReply, error) {
	s := c.s

	targets, err := s.resTargets(q.Client)
	if err != nil {
		return nil, err
	}

	reply := &proto.ResQueryResourceBytesReply{}

	for _, spec := range q.Specs {
		for _, o := range targets {
			for _, id := range o.used() {
				r := s.res[id]
				kind := uint32(s.intern(resourceType(r)))

				if spec.Resource != 0 && spec.Resource != id || spec.Type != 0 && spec.Type != kind {
					continue
				}

				bytes, refs := resourceBytes(r)
				reply.Sizes = append(reply.Sizes, proto.ResResourceSizeValue{Size: proto.ResResourceSizeSpec{
					Spec: proto.ResResourceIdSpec{Resource: id, Type: kind}, Bytes: bytes, RefCount: refs, UseCount: 1,
				}})
			}
		}
	}

	return reply, nil
}
