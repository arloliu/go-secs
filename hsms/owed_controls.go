package hsms

import (
	"slices"
	"sync"
)

// owedControls lists the control messages of one generation that wait in its send queue, in queue order.
//
// The responder of a Select commits Selected before its Select.rsp is on the wire,
// so data could be written first and reach a peer that is not Selected yet.
// A data write therefore first writes what is owed, up to and including the last such Select.rsp:
// the control messages keep their order, and data follows the answer that allows it.
// The turn of a message in the queue then finds it written, and writes nothing.
//
// Data does not wait for the queue to get there,
// because on the async path the Select.rsp can be queued behind that very data message.
//
// mu is a leaf lock: it is taken under epoch.writeMu and under connection.genGate, and nothing blocks while it is held.
type owedControls struct {
	mu   sync.Mutex
	list []owedControl
}

type owedControl struct {
	msg *ControlMessage
	// accepts marks the Select.rsp of a Select commit that succeeded.
	accepts bool
	written bool
}

// commit runs cas, a Select commit, and records rsp as its answer if it succeeds.
// Both happen in one step, so next never sees the commit without the answer.
func (o *owedControls) commit(rsp *ControlMessage, cas func() bool) bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	if !cas() {
		return false
	}

	o.list = append(o.list, owedControl{msg: rsp, accepts: true})

	return true
}

// add records msg, which is about to enter the send queue, unless commit has done so already.
func (o *owedControls) add(msg *ControlMessage) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.index(msg) < 0 {
		o.list = append(o.list, owedControl{msg: msg})
	}
}

// remove forgets msg and reports whether a data write has already written it.
func (o *owedControls) remove(msg *ControlMessage) (written bool) {
	o.mu.Lock()
	defer o.mu.Unlock()

	i := o.index(msg)
	if i < 0 {
		return false
	}

	written = o.list[i].written
	o.list = slices.Delete(o.list, i, i+1)

	return written
}

// next returns the message a data write has to write first, or nil.
// ready is the result of selected, and is read in one step with the list:
// when it is true and the message is nil, every Select.rsp owed so far is on the wire.
func (o *owedControls) next(selected func() bool) (msg *ControlMessage, ready bool) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if !selected() {
		return nil, false
	}

	if slices.ContainsFunc(o.list, func(c owedControl) bool { return c.accepts && !c.written }) {
		i := slices.IndexFunc(o.list, func(c owedControl) bool { return !c.written })

		return o.list[i].msg, true
	}

	return nil, true
}

// wrote records that a data write has written msg ahead of its turn.
func (o *owedControls) wrote(msg *ControlMessage) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if i := o.index(msg); i >= 0 {
		o.list[i].written = true
	}
}

// index returns the position of msg, or -1. The caller holds mu.
func (o *owedControls) index(msg *ControlMessage) int {
	return slices.IndexFunc(o.list, func(c owedControl) bool { return c.msg == msg })
}
