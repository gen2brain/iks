package iks

import (
	"math"
	"math/bits"
	"slices"
	"time"

	"github.com/gen2brain/iks/internal/proto"
)

const (
	serverTimeID proto.SyncCounter = 0x110
	idleTimeID   proto.SyncCounter = 0x111

	maxWaits = 1024
)

const (
	counterClient = iota
	counterServerTime
	counterIdleTime
)

type syncCounter struct {
	id       proto.SyncCounter
	value    int64
	system   int
	triggers []*syncTrigger
	gone     bool
}

type syncTrigger struct {
	counter   *syncCounter
	valueType uint32
	testType  uint32
	wait      int64
	test      int64
	threshold int64
	alarm     *syncAlarm
	await     *syncAwait
}

type syncAlarm struct {
	id      proto.SyncAlarm
	c       *client
	trigger syncTrigger
	delta   int64
	events  bool
	others  []*client
	state   uint8
}

type syncAwait struct {
	c        *client
	triggers []*syncTrigger
	fences   []*syncFence
}

type syncFence struct {
	id        proto.SyncFence
	triggered bool
	gone      bool
	awaits    []*syncAwait
}

type syncState struct {
	serverTime *syncCounter
	idleTime   *syncCounter
	lastInput  uint64
	timer      *time.Timer
	due        uint64
}

func int64Of(v proto.SyncInt64) int64 { return int64(v.Hi)<<32 | int64(v.Lo) }

func syncInt64(v int64) proto.SyncInt64 {
	return proto.SyncInt64{Hi: int32(v >> 32), Lo: uint32(v)}
}

func addInt64(a, b int64) (int64, bool) {
	sum := a + b
	return sum, (sum > a) == (b > 0)
}

func (s *Server) startSync() {
	s.sync.serverTime = &syncCounter{id: serverTimeID, system: counterServerTime}
	s.sync.idleTime = &syncCounter{id: idleTimeID, system: counterIdleTime}
	s.res[uint32(serverTimeID)] = s.sync.serverTime
	s.res[uint32(idleTimeID)] = s.sync.idleTime
}

func (s *Server) counter(id proto.SyncCounter) (*syncCounter, error) {
	ct, ok := s.res[uint32(id)].(*syncCounter)
	if !ok {
		return nil, bad(proto.SyncBadCounter, uint32(id))
	}

	return ct, nil
}

func (s *Server) alarm(id proto.SyncAlarm) (*syncAlarm, error) {
	a, ok := s.res[uint32(id)].(*syncAlarm)
	if !ok {
		return nil, bad(proto.SyncBadAlarm, uint32(id))
	}

	return a, nil
}

func (s *Server) fence(id proto.SyncFence) (*syncFence, error) {
	f, ok := s.res[uint32(id)].(*syncFence)
	if !ok {
		return nil, bad(proto.SyncBadFence, uint32(id))
	}

	return f, nil
}

func (s *Server) systemValue(ct *syncCounter) int64 {
	now := s.ticks()

	if ct.system == counterIdleTime {
		return int64(now - min(now, s.sync.lastInput))
	}

	return int64(now)
}

func (s *Server) refreshCounter(ct *syncCounter) {
	if ct != nil && ct.system != counterClient {
		s.setCounter(ct, s.systemValue(ct))
	}
}

func (t *syncTrigger) check(old int64) bool {
	now := t.counter.value

	switch t.testType {
	case proto.SyncTESTTYPEPositiveTransition:
		return old < t.test && now >= t.test
	case proto.SyncTESTTYPENegativeTransition:
		return old > t.test && now <= t.test
	case proto.SyncTESTTYPEPositiveComparison:
		return now >= t.test
	}

	return now <= t.test
}

func (t *syncTrigger) positive() bool {
	return t.testType == proto.SyncTESTTYPEPositiveTransition || t.testType == proto.SyncTESTTYPEPositiveComparison
}

func (t *syncTrigger) attach(ct *syncCounter) {
	if t.counter == ct {
		return
	}

	t.detach()

	if t.counter = ct; ct != nil {
		ct.triggers = append(ct.triggers, t)
	}
}

func (t *syncTrigger) detach() {
	if ct := t.counter; ct != nil {
		ct.triggers = slices.DeleteFunc(ct.triggers, func(o *syncTrigger) bool { return o == t })
		t.counter = nil
	}
}

func (s *Server) setCounter(ct *syncCounter, value int64) {
	old := ct.value
	ct.value = value

	for _, t := range slices.Clone(ct.triggers) {
		if t.counter != ct || !t.check(old) {
			continue
		}

		if t.alarm != nil {
			s.alarmFired(t.alarm)
		} else {
			s.awaitFired(t.await)
		}
	}
}

func (s *Server) alarmNotify(a *syncAlarm) {
	ev := &proto.SyncAlarmNotifyEvent{Alarm: a.id, AlarmValue: syncInt64(a.trigger.test), Timestamp: s.now(), State: a.state}

	if ct := a.trigger.counter; ct != nil {
		ev.CounterValue = syncInt64(ct.value)
	}

	if a.events {
		a.c.send(ev)
	}

	for _, o := range a.others {
		o.send(ev)
	}
}

func (s *Server) alarmFired(a *syncAlarm) {
	if a.state != proto.SyncALARMSTATEActive {
		return
	}

	t := &a.trigger
	comparison := t.testType == proto.SyncTESTTYPEPositiveComparison || t.testType == proto.SyncTESTTYPENegativeComparison

	if a.delta == 0 && comparison {
		a.state = proto.SyncALARMSTATEInactive
	}

	next := t.test

	if a.state == proto.SyncALARMSTATEActive {
		ok := true

		if comparison {
			next, ok = stepPast(t.test, t.counter.value, a.delta)
		} else {
			next, ok = addInt64(t.test, a.delta)
		}

		if !ok {
			next = t.test
			a.state = proto.SyncALARMSTATEInactive
		}
	}

	s.alarmNotify(a)
	t.test = next
}

func stepPast(test, value, delta int64) (int64, bool) {
	gap, step := uint64(value)-uint64(test), uint64(delta)
	if delta < 0 {
		gap, step = uint64(test)-uint64(value), uint64(-delta)
	}

	steps := gap/step + 1

	high, move := bits.Mul64(steps, step)
	if high != 0 {
		return 0, false
	}

	if delta > 0 {
		if move > uint64(math.MaxInt64)-uint64(test) {
			return 0, false
		}

		return int64(uint64(test) + move), true
	}

	if move > uint64(test)+1<<63 {
		return 0, false
	}

	return int64(uint64(test) - move), true
}

func (s *Server) endAwait(a *syncAwait) {
	for _, t := range a.triggers {
		t.detach()
	}

	for _, f := range a.fences {
		f.awaits = slices.DeleteFunc(f.awaits, func(o *syncAwait) bool { return o == a })
	}

	if a.c.await == a {
		a.c.await = nil
		s.grab.Broadcast()
	}
}

func (s *Server) awaitFired(a *syncAwait) {
	if a.c.await != a {
		return
	}

	var events []*proto.SyncCounterNotifyEvent

	for _, t := range a.triggers {
		ct := t.counter
		if ct == nil {
			continue
		}

		ev := &proto.SyncCounterNotifyEvent{Counter: ct.id, WaitValue: syncInt64(t.test), CounterValue: syncInt64(ct.value), Timestamp: s.now(), Destroyed: ct.gone}

		if !ct.gone {
			diff, ok := addInt64(ct.value, -t.test)
			if t.test == math.MinInt64 {
				ok = false
			}

			if !ok || t.positive() && diff < t.threshold || !t.positive() && diff > t.threshold {
				continue
			}
		}

		events = append(events, ev)
	}

	for i, ev := range events {
		ev.Count = uint16(min(len(events)-1-i, math.MaxUint16))
		a.c.send(ev)
	}

	s.endAwait(a)
}

func (s *Server) destroyCounter(ct *syncCounter) {
	ct.gone = true

	for _, t := range slices.Clone(ct.triggers) {
		if t.counter != ct {
			continue
		}

		if a := t.alarm; a != nil {
			a.state = proto.SyncALARMSTATEInactive
			s.alarmNotify(a)
			t.detach()
		} else {
			s.awaitFired(t.await)
		}
	}

	ct.triggers = nil
	delete(s.res, uint32(ct.id))
}

func (s *Server) destroyAlarm(a *syncAlarm) {
	a.state = proto.SyncALARMSTATEDestroyed
	s.alarmNotify(a)
	a.trigger.detach()
	delete(s.res, uint32(a.id))
}

func (s *Server) triggerFence(f *syncFence) {
	f.triggered = true

	for _, a := range slices.Clone(f.awaits) {
		s.endAwait(a)
	}
}

func (s *Server) destroyFence(f *syncFence) {
	f.gone = true

	for _, a := range slices.Clone(f.awaits) {
		s.endAwait(a)
	}

	delete(s.res, uint32(f.id))
}

func (s *Server) syncForget(c *client) {
	if c.await != nil {
		a := c.await
		c.await = nil
		s.endAwait(a)
	}

	for _, r := range s.res {
		if a, ok := r.(*syncAlarm); ok {
			a.others = slices.DeleteFunc(a.others, func(o *client) bool { return o == c })
		}
	}
}

func (s *Server) syncInput() {
	idle := s.sync.idleTime

	if len(idle.triggers) > 0 {
		s.refreshCounter(idle)
	}

	s.sync.lastInput = s.ticks()

	if len(idle.triggers) > 0 {
		s.setCounter(idle, 0)
		s.syncArm()
	}
}

func (s *Server) syncArm() {
	if s.closed {
		return
	}

	wait := int64(-1)

	for _, ct := range []*syncCounter{s.sync.serverTime, s.sync.idleTime} {
		value := s.systemValue(ct)

		for _, t := range ct.triggers {
			if !t.positive() || t.alarm != nil && t.alarm.state != proto.SyncALARMSTATEActive {
				continue
			}

			if left := max(t.test-value, 1); t.test > ct.value && (wait < 0 || left < wait) {
				wait = left
			}
		}
	}

	if wait < 0 {
		return
	}

	due := s.ticks() + uint64(min(wait, math.MaxInt32))
	if s.sync.timer != nil {
		if s.sync.due != 0 && s.sync.due <= due {
			return
		}

		s.sync.timer.Stop()
	}

	s.sync.due = due
	s.sync.timer = time.AfterFunc(time.Duration(min(wait, math.MaxInt32))*time.Millisecond, func() {
		s.locked("SYNC timer", func() {
			s.sync.due = 0

			if s.closed {
				return
			}

			s.refreshCounter(s.sync.serverTime)
			s.refreshCounter(s.sync.idleTime)
			s.syncArm()
			s.settle()
		})
	})
}

func (c *client) SyncInitialize(q *proto.SyncInitializeRequest) (*proto.SyncInitializeReply, error) {
	return &proto.SyncInitializeReply{MajorVersion: 3, MinorVersion: 1}, nil
}

func (c *client) SyncListSystemCounters(q *proto.SyncListSystemCountersRequest) (*proto.SyncListSystemCountersReply, error) {
	return &proto.SyncListSystemCountersReply{Counters: []proto.SyncSystemcounter{
		{Counter: serverTimeID, Resolution: syncInt64(1), Name: "SERVERTIME"},
		{Counter: idleTimeID, Resolution: syncInt64(1), Name: "IDLETIME"},
	}}, nil
}

func (c *client) SyncCreateCounter(q *proto.SyncCreateCounterRequest) error {
	if err := c.fresh(uint32(q.Id)); err != nil {
		return err
	}

	c.s.res[uint32(q.Id)] = &syncCounter{id: q.Id, value: int64Of(q.InitialValue)}

	return nil
}

func (c *client) SyncDestroyCounter(q *proto.SyncDestroyCounterRequest) error {
	ct, err := c.s.counter(q.Counter)
	if err != nil {
		return err
	}

	if ct.system != counterClient {
		return bad(proto.BadAccess, uint32(q.Counter))
	}

	c.s.destroyCounter(ct)

	return nil
}

func (c *client) SyncQueryCounter(q *proto.SyncQueryCounterRequest) (*proto.SyncQueryCounterReply, error) {
	ct, err := c.s.counter(q.Counter)
	if err != nil {
		return nil, err
	}

	c.s.refreshCounter(ct)

	return &proto.SyncQueryCounterReply{CounterValue: syncInt64(ct.value)}, nil
}

func (c *client) SyncSetCounter(q *proto.SyncSetCounterRequest) error {
	ct, err := c.s.counter(q.Counter)
	if err != nil {
		return err
	}

	if ct.system != counterClient {
		return bad(proto.BadAccess, uint32(q.Counter))
	}

	c.s.setCounter(ct, int64Of(q.Value))

	return nil
}

func (c *client) SyncChangeCounter(q *proto.SyncChangeCounterRequest) error {
	ct, err := c.s.counter(q.Counter)
	if err != nil {
		return err
	}

	if ct.system != counterClient {
		return bad(proto.BadAccess, uint32(q.Counter))
	}

	value, ok := addInt64(ct.value, int64Of(q.Amount))
	if !ok {
		return bad(proto.BadValue, uint32(q.Amount.Hi))
	}

	c.s.setCounter(ct, value)

	return nil
}

func (s *Server) aim(t *syncTrigger, ct *syncCounter) error {
	if t.valueType != proto.SyncVALUETYPEAbsolute && t.valueType != proto.SyncVALUETYPERelative {
		return bad(proto.BadValue, t.valueType)
	}

	if t.testType > proto.SyncTESTTYPENegativeComparison {
		return bad(proto.BadValue, t.testType)
	}

	s.refreshCounter(ct)

	if t.valueType == proto.SyncVALUETYPEAbsolute {
		t.test = t.wait
		return nil
	}

	if ct == nil {
		return bad(proto.BadMatch, 0)
	}

	test, ok := addInt64(ct.value, t.wait)
	if !ok {
		return bad(proto.BadValue, uint32(t.wait>>32))
	}

	t.test = test

	return nil
}

func (c *client) SyncAwait(q *proto.SyncAwaitRequest) error {
	s := c.s

	if len(q.WaitList) == 0 {
		return bad(proto.BadValue, 0)
	}

	if len(q.WaitList) > maxWaits {
		return bad(proto.BadAlloc, 0)
	}

	a := &syncAwait{c: c}
	counters := make([]*syncCounter, len(q.WaitList))

	for i, w := range q.WaitList {
		ct, err := s.counter(w.Trigger.Counter)
		if err != nil {
			return err
		}

		t := &syncTrigger{valueType: w.Trigger.WaitType, testType: w.Trigger.TestType, wait: int64Of(w.Trigger.WaitValue), threshold: int64Of(w.EventThreshold), await: a}
		if err := s.aim(t, ct); err != nil {
			return err
		}

		counters[i] = ct
		a.triggers = append(a.triggers, t)
	}

	for i, t := range a.triggers {
		t.attach(counters[i])
	}

	c.await = a

	for _, t := range a.triggers {
		if t.check(t.counter.value) {
			s.awaitFired(a)
			break
		}
	}

	s.syncArm()

	return nil
}

func (c *client) setAlarm(a *syncAlarm, mask uint32, counter proto.SyncCounter, valueType uint32, value proto.SyncInt64, testType uint32, delta proto.SyncInt64, events uint32) error {
	s := c.s

	if mask&^(proto.SyncCAEvents<<1-1) != 0 {
		return bad(proto.BadValue, mask)
	}

	t := a.trigger
	ct := t.counter
	step := a.delta

	if mask&proto.SyncCACounter != 0 {
		ct = nil

		if counter != 0 {
			found, err := s.counter(counter)
			if err != nil {
				return err
			}

			ct = found
		}
	}

	if mask&proto.SyncCAValueType != 0 {
		t.valueType = valueType
	}

	if mask&proto.SyncCAValue != 0 {
		t.wait = int64Of(value)
	}

	if mask&proto.SyncCATestType != 0 {
		t.testType = testType
	}

	if mask&proto.SyncCADelta != 0 {
		step = int64Of(delta)
	}

	if mask&proto.SyncCAEvents != 0 && events > 1 {
		return bad(proto.BadValue, events)
	}

	if t.testType > proto.SyncTESTTYPENegativeComparison {
		return bad(proto.BadValue, t.testType)
	}

	if mask&(proto.SyncCADelta|proto.SyncCATestType) != 0 && (t.positive() && step < 0 || !t.positive() && step > 0) {
		return bad(proto.BadMatch, 0)
	}

	if mask&(proto.SyncCAValueType|proto.SyncCAValue) != 0 {
		if err := s.aim(&t, ct); err != nil {
			return err
		}
	} else if t.valueType > proto.SyncVALUETYPERelative {
		return bad(proto.BadValue, t.valueType)
	}

	if mask&proto.SyncCAEvents != 0 {
		switch {
		case c == a.c:
			a.events = events != 0
		case events != 0 && !slices.Contains(a.others, c):
			a.others = append(a.others, c)
		case events == 0:
			a.others = slices.DeleteFunc(a.others, func(o *client) bool { return o == c })
		}
	}

	a.trigger.valueType, a.trigger.testType, a.trigger.wait, a.trigger.test = t.valueType, t.testType, t.wait, t.test
	a.delta = step
	a.trigger.attach(ct)
	a.state = proto.SyncALARMSTATEActive

	if ct == nil {
		a.state = proto.SyncALARMSTATEInactive
	} else if a.trigger.check(ct.value) {
		s.alarmFired(a)
	}

	s.syncArm()

	return nil
}

func (c *client) SyncCreateAlarm(q *proto.SyncCreateAlarmRequest) error {
	if err := c.fresh(uint32(q.Id)); err != nil {
		return err
	}

	a := &syncAlarm{id: q.Id, c: c, delta: 1, events: true, state: proto.SyncALARMSTATEInactive}
	a.trigger = syncTrigger{testType: proto.SyncTESTTYPEPositiveComparison, alarm: a}

	c.s.res[uint32(q.Id)] = a

	if err := c.setAlarm(a, q.ValueMask, q.Counter, q.ValueType, q.Value, q.TestType, q.Delta, q.Events); err != nil {
		delete(c.s.res, uint32(q.Id))
		return err
	}

	return nil
}

func (c *client) SyncChangeAlarm(q *proto.SyncChangeAlarmRequest) error {
	a, err := c.s.alarm(q.Id)
	if err != nil {
		return err
	}

	return c.setAlarm(a, q.ValueMask, q.Counter, q.ValueType, q.Value, q.TestType, q.Delta, q.Events)
}

func (c *client) SyncDestroyAlarm(q *proto.SyncDestroyAlarmRequest) error {
	a, err := c.s.alarm(q.Alarm)
	if err != nil {
		return err
	}

	c.s.destroyAlarm(a)

	return nil
}

func (c *client) SyncQueryAlarm(q *proto.SyncQueryAlarmRequest) (*proto.SyncQueryAlarmReply, error) {
	a, err := c.s.alarm(q.Alarm)
	if err != nil {
		return nil, err
	}

	reply := &proto.SyncQueryAlarmReply{
		Trigger: proto.SyncTrigger{WaitType: proto.SyncVALUETYPEAbsolute, WaitValue: syncInt64(a.trigger.test), TestType: a.trigger.testType},
		Delta:   syncInt64(a.delta), Events: a.events, State: a.state,
	}

	if c != a.c {
		reply.Events = slices.Contains(a.others, c)
	}

	if ct := a.trigger.counter; ct != nil {
		reply.Trigger.Counter = ct.id
	}

	return reply, nil
}

func (c *client) prioritized(id uint32) (*client, error) {
	if id == 0 {
		return c, nil
	}

	if o := c.s.owner(id); o != nil && !o.gone {
		return o, nil
	}

	return nil, bad(proto.BadMatch, id)
}

func (c *client) SyncSetPriority(q *proto.SyncSetPriorityRequest) error {
	o, err := c.prioritized(q.Id)
	if err != nil {
		return err
	}

	o.priority = q.Priority

	return nil
}

func (c *client) SyncGetPriority(q *proto.SyncGetPriorityRequest) (*proto.SyncGetPriorityReply, error) {
	o, err := c.prioritized(q.Id)
	if err != nil {
		return nil, err
	}

	return &proto.SyncGetPriorityReply{Priority: o.priority}, nil
}

func (c *client) SyncCreateFence(q *proto.SyncCreateFenceRequest) error {
	if _, _, err := c.s.drawable(q.Drawable); err != nil {
		return err
	}

	if err := c.fresh(uint32(q.Fence)); err != nil {
		return err
	}

	c.s.res[uint32(q.Fence)] = &syncFence{id: q.Fence, triggered: q.InitiallyTriggered}

	return nil
}

func (c *client) SyncTriggerFence(q *proto.SyncTriggerFenceRequest) error {
	f, err := c.s.fence(q.Fence)
	if err != nil {
		return err
	}

	c.s.triggerFence(f)
	c.s.presentRun()

	return nil
}

func (c *client) SyncResetFence(q *proto.SyncResetFenceRequest) error {
	f, err := c.s.fence(q.Fence)
	if err != nil {
		return err
	}

	if !f.triggered {
		return bad(proto.BadMatch, 0)
	}

	f.triggered = false

	return nil
}

func (c *client) SyncDestroyFence(q *proto.SyncDestroyFenceRequest) error {
	f, err := c.s.fence(q.Fence)
	if err != nil {
		return err
	}

	c.s.destroyFence(f)
	c.s.presentRun()

	return nil
}

func (c *client) SyncQueryFence(q *proto.SyncQueryFenceRequest) (*proto.SyncQueryFenceReply, error) {
	f, err := c.s.fence(q.Fence)
	if err != nil {
		return nil, err
	}

	return &proto.SyncQueryFenceReply{Triggered: f.triggered}, nil
}

func (c *client) SyncAwaitFence(q *proto.SyncAwaitFenceRequest) error {
	if len(q.FenceList) == 0 {
		return bad(proto.BadValue, 0)
	}

	if len(q.FenceList) > maxWaits {
		return bad(proto.BadAlloc, 0)
	}

	a := &syncAwait{c: c}

	for _, id := range q.FenceList {
		f, err := c.s.fence(id)
		if err != nil {
			return err
		}

		if f.triggered {
			return nil
		}

		a.fences = append(a.fences, f)
	}

	for _, f := range a.fences {
		f.awaits = append(f.awaits, a)
	}

	c.await = a

	return nil
}
