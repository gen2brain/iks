package iks

import (
	"fmt"
	"slices"

	"github.com/gen2brain/iks/internal/proto"
)

var extensions = []struct {
	name       string
	opcode     uint8
	firstEvent uint8
	firstError uint8
}{
	{"BIG-REQUESTS", opBigRequests, 0, 0},
	{proto.XCMiscName, proto.XCMiscMajorOpcode, proto.XCMiscFirstEvent, proto.XCMiscFirstError},
	{proto.ShapeName, proto.ShapeMajorOpcode, proto.ShapeFirstEvent, proto.ShapeFirstError},
	{proto.RenderName, proto.RenderMajorOpcode, proto.RenderFirstEvent, proto.RenderFirstError},
	{proto.XFixesName, proto.XFixesMajorOpcode, proto.XFixesFirstEvent, proto.XFixesFirstError},
	{proto.GenericEventName, proto.GenericEventMajorOpcode, proto.GenericEventFirstEvent, proto.GenericEventFirstError},
	{proto.InputName, proto.InputMajorOpcode, proto.InputFirstEvent, proto.InputFirstError},
	{proto.XkbName, proto.XkbMajorOpcode, proto.XkbFirstEvent, proto.XkbFirstError},
	{proto.RandRName, proto.RandRMajorOpcode, proto.RandRFirstEvent, proto.RandRFirstError},
	{proto.SyncName, proto.SyncMajorOpcode, proto.SyncFirstEvent, proto.SyncFirstError},
	{proto.CompositeName, proto.CompositeMajorOpcode, proto.CompositeFirstEvent, proto.CompositeFirstError},
	{proto.DamageName, proto.DamageMajorOpcode, proto.DamageFirstEvent, proto.DamageFirstError},
	{proto.DPMSName, proto.DPMSMajorOpcode, proto.DPMSFirstEvent, proto.DPMSFirstError},
	{proto.ResName, proto.ResMajorOpcode, proto.ResFirstEvent, proto.ResFirstError},
	{proto.ScreenSaverName, proto.ScreenSaverMajorOpcode, proto.ScreenSaverFirstEvent, proto.ScreenSaverFirstError},
	{proto.TestName, proto.TestMajorOpcode, proto.TestFirstEvent, proto.TestFirstError},
	{proto.XineramaName, proto.XineramaMajorOpcode, proto.XineramaFirstEvent, proto.XineramaFirstError},
	{proto.PresentName, proto.PresentMajorOpcode, proto.PresentFirstEvent, proto.PresentFirstError},
}

func requestName(opcode, minor uint8) string {
	name := ""

	switch opcode {
	case opBigRequests:
		name = "BigReqEnable"
	case proto.XCMiscMajorOpcode:
		name = proto.XCMiscRequestName(minor)
	case proto.ShapeMajorOpcode:
		name = proto.ShapeRequestName(minor)
	case proto.RenderMajorOpcode:
		name = proto.RenderRequestName(minor)
	case proto.XFixesMajorOpcode:
		name = proto.XFixesRequestName(minor)
	case proto.GenericEventMajorOpcode:
		name = proto.GenericEventRequestName(minor)
	case proto.InputMajorOpcode:
		name = proto.InputRequestName(minor)
	case proto.XkbMajorOpcode:
		name = proto.XkbRequestName(minor)
	case proto.RandRMajorOpcode:
		name = proto.RandRRequestName(minor)
	case proto.SyncMajorOpcode:
		name = proto.SyncRequestName(minor)
	case proto.CompositeMajorOpcode:
		name = proto.CompositeRequestName(minor)
	case proto.DamageMajorOpcode:
		name = proto.DamageRequestName(minor)
	case proto.DPMSMajorOpcode:
		name = proto.DPMSRequestName(minor)
	case proto.ResMajorOpcode:
		name = proto.ResRequestName(minor)
	case proto.ScreenSaverMajorOpcode:
		name = proto.ScreenSaverRequestName(minor)
	case proto.TestMajorOpcode:
		name = proto.TestRequestName(minor)
	case proto.XineramaMajorOpcode:
		name = proto.XineramaRequestName(minor)
	case proto.PresentMajorOpcode:
		name = proto.PresentRequestName(minor)
	default:
		name = proto.RequestName(opcode)
	}

	if name == "" {
		return fmt.Sprintf("request %d.%d", opcode, minor)
	}

	return name
}

const maxIDList = 1 << 16

func (c *client) extension(opcode, minor uint8, r *proto.Reader) error {
	switch opcode {
	case opBigRequests:
		if minor != 0 {
			return bad(proto.BadRequest, 0)
		}

		if !r.Done() {
			return proto.ErrLength
		}

		c.big = true

		start := c.w.BeginReply(0, uint16(c.seq))
		c.w.U32(maxBigRequest)
		c.w.EndReply(start)

		return nil
	case proto.XCMiscMajorOpcode:
		return proto.DispatchXCMisc(c, minor, r, c.w, uint16(c.seq))
	case proto.ShapeMajorOpcode:
		return proto.DispatchShape(c, minor, r, c.w, uint16(c.seq))
	case proto.RenderMajorOpcode:
		return proto.DispatchRender(c, minor, r, c.w, uint16(c.seq))
	case proto.XFixesMajorOpcode:
		return c.fixes(minor, r)
	case proto.GenericEventMajorOpcode:
		return proto.DispatchGenericEvent(c, minor, r, c.w, uint16(c.seq))
	case proto.InputMajorOpcode:
		return proto.DispatchInput(c, minor, r, c.w, uint16(c.seq))
	case proto.XkbMajorOpcode:
		return proto.DispatchXkb(c, minor, r, c.w, uint16(c.seq))
	case proto.RandRMajorOpcode:
		return proto.DispatchRandR(c, minor, r, c.w, uint16(c.seq))
	case proto.SyncMajorOpcode:
		return proto.DispatchSync(c, minor, r, c.w, uint16(c.seq))
	case proto.CompositeMajorOpcode:
		return proto.DispatchComposite(c, minor, r, c.w, uint16(c.seq))
	case proto.DamageMajorOpcode:
		return proto.DispatchDamage(c, minor, r, c.w, uint16(c.seq))
	case proto.DPMSMajorOpcode:
		return proto.DispatchDPMS(c, minor, r, c.w, uint16(c.seq))
	case proto.ResMajorOpcode:
		return proto.DispatchRes(c, minor, r, c.w, uint16(c.seq))
	case proto.ScreenSaverMajorOpcode:
		return proto.DispatchScreenSaver(c, minor, r, c.w, uint16(c.seq))
	case proto.TestMajorOpcode:
		return proto.DispatchTest(c, minor, r, c.w, uint16(c.seq))
	case proto.XineramaMajorOpcode:
		return proto.DispatchXinerama(c, minor, r, c.w, uint16(c.seq))
	case proto.PresentMajorOpcode:
		return proto.DispatchPresent(c, minor, r, c.w, uint16(c.seq))
	}

	return bad(proto.BadRequest, 0)
}

func (c *client) QueryExtension(q *proto.QueryExtensionRequest) (*proto.QueryExtensionReply, error) {
	if c.s.cfg.Trace != nil {
		c.s.cfg.Trace(int(c.base>>idShift), "QueryExtension "+q.Name, nil)
	}

	for _, e := range extensions {
		if e.name == q.Name {
			return &proto.QueryExtensionReply{Present: true, MajorOpcode: e.opcode, FirstEvent: e.firstEvent, FirstError: e.firstError}, nil
		}
	}

	return &proto.QueryExtensionReply{}, nil
}

func (c *client) ListExtensions(q *proto.ListExtensionsRequest) (*proto.ListExtensionsReply, error) {
	reply := &proto.ListExtensionsReply{}
	for _, e := range extensions {
		reply.Names = append(reply.Names, proto.Str{Name: e.name})
	}

	return reply, nil
}

func (c *client) XCMiscGetVersion(q *proto.XCMiscGetVersionRequest) (*proto.XCMiscGetVersionReply, error) {
	return &proto.XCMiscGetVersionReply{ServerMajorVersion: 1, ServerMinorVersion: 1}, nil
}

func (c *client) used() []uint32 {
	var ids []uint32

	for id := range c.s.res {
		if id&^idMask == c.base {
			ids = append(ids, id)
		}
	}

	slices.Sort(ids)

	return ids
}

func (c *client) XCMiscGetXIDRange(q *proto.XCMiscGetXIDRangeRequest) (*proto.XCMiscGetXIDRangeReply, error) {
	reply := &proto.XCMiscGetXIDRangeReply{}
	next := c.base

	gap := func(end uint32) {
		if end-next > reply.Count {
			reply.StartId, reply.Count = next, end-next
		}
	}

	for _, id := range c.used() {
		gap(id)
		next = id + 1
	}

	gap(c.base + idMask + 1)

	return reply, nil
}

func (c *client) XCMiscGetXIDList(q *proto.XCMiscGetXIDListRequest) (*proto.XCMiscGetXIDListReply, error) {
	reply := &proto.XCMiscGetXIDListReply{}
	used := c.used()
	want := min(q.Count, maxIDList)

	for id := c.base; id <= c.base+idMask && uint32(len(reply.Ids)) < want; id++ {
		if len(used) > 0 && used[0] == id {
			used = used[1:]
			continue
		}

		reply.Ids = append(reply.Ids, id)
	}

	return reply, nil
}
