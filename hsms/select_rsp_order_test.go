package hsms

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
)

func mustSelectRsp(t *testing.T, sb byte) *ControlMessage {
	t.Helper()

	rsp, err := NewSelectRsp(NewSelectReq(ControlSessionID, [4]byte{0, 0, 0, sb}), SelectStatusSuccess)
	require.NoError(t, err)

	return rsp
}

// newSelectResponder returns a connection whose responder has just committed Selected and still owes the peer rsp.
// Nothing drains its send queue: a test runs a message's turn with takeTurns.
func newSelectResponder(t *testing.T) (c *connection, tr *mockTransport, rsp *ControlMessage) {
	t.Helper()

	c, tr = newTestSendConn(t, NotSelectedState)
	rsp = mustSelectRsp(t, 1)
	require.True(t, c.CommitSelectedOwingFromGeneration(c.CurrentGeneration(), rsp))

	return c, tr, rsp
}

// takeTurns writes what the send queue holds, as drainSendCh does.
func takeTurns(t *testing.T, c *connection) {
	t.Helper()

	e := c.cur.Load()
	for len(e.sendCh) > 0 {
		require.NoError(t, c.writeFrame(t.Context(), e, (<-e.sendCh).msg))
	}
}

func dataMsg(t *testing.T, sb byte) *DataMessage {
	t.Helper()

	return mustSendData(t, [4]byte{0, 0, 1, sb}, false)
}

func frames(msgs ...Message) [][]byte {
	out := make([][]byte, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, m.ToBytes())
	}

	return out
}

// TestSelectRsp_WrittenBeforeData proves a data message written after the Select commit still follows the Select.rsp,
// whether the response has reached the send queue by then or not, and that the response is written once.
// A peer that reads the data first is not Selected yet and rejects it (E37 §7.10.3).
func TestSelectRsp_WrittenBeforeData(t *testing.T) {
	for _, queued := range []bool{false, true} {
		c, tr, rsp := newSelectResponder(t)
		first, second := dataMsg(t, 1), dataMsg(t, 2)

		if queued {
			require.NoError(t, c.SendAsync(t.Context(), rsp))
		}
		require.NoError(t, c.WriteMessageNoReply(t.Context(), first))
		if !queued {
			require.NoError(t, c.SendAsync(t.Context(), rsp))
		}
		takeTurns(t, c)
		require.NoError(t, c.WriteMessageNoReply(t.Context(), second))

		require.Equal(t, frames(rsp, first, second), tr.writtenFrames(), "queued=%v", queued)
		require.Empty(t, c.cur.Load().owed.list)
	}
}

// TestSelectRsp_OwnTurnFirst covers the usual order: the response is written in its turn, and data adds nothing.
func TestSelectRsp_OwnTurnFirst(t *testing.T) {
	c, tr, rsp := newSelectResponder(t)
	data := dataMsg(t, 1)

	require.NoError(t, c.SendAsync(t.Context(), rsp))
	takeTurns(t, c)
	require.NoError(t, c.WriteMessageNoReply(t.Context(), data))

	require.Equal(t, frames(rsp, data), tr.writtenFrames())
}

// TestSelectRsp_AsyncDataAheadInQueue covers data that entered the send queue before the response did.
// Its turn comes first, so it has to write the response itself: waiting for the response's turn would never end.
func TestSelectRsp_AsyncDataAheadInQueue(t *testing.T) {
	c, tr, rsp := newSelectResponder(t)
	data := dataMsg(t, 1)

	require.NoError(t, c.SendAsync(t.Context(), data))
	require.NoError(t, c.SendAsync(t.Context(), rsp))
	takeTurns(t, c)

	require.Equal(t, frames(rsp, data), tr.writtenFrames())
}

// TestSelectRsp_RefusedCommitOwesNothing covers a commit that finds the link Selected already.
// Its Select is answered with status 1, so data must not write the status-0 response.
func TestSelectRsp_RefusedCommitOwesNothing(t *testing.T) {
	c, tr := newTestSendConn(t, SelectedState)
	data := dataMsg(t, 1)

	require.False(t, c.CommitSelectedOwingFromGeneration(c.CurrentGeneration(), mustSelectRsp(t, 1)))
	require.NoError(t, c.WriteMessageNoReply(t.Context(), data))

	require.Equal(t, frames(data), tr.writtenFrames())
}

// TestSelectRsp_KeepsControlOrder covers a peer that selects, deselects and selects again
// before the send queue moves: the data write must not put the second Select.rsp ahead of the Deselect.rsp.
func TestSelectRsp_KeepsControlOrder(t *testing.T) {
	c, tr, rsp1 := newSelectResponder(t)
	gen := c.CurrentGeneration()
	deselect, err := NewDeselectRsp(NewDeselectReq(ControlSessionID, [4]byte{0, 0, 0, 2}), DeselectStatusSuccess)
	require.NoError(t, err)
	rsp2, data := mustSelectRsp(t, 3), dataMsg(t, 1)

	require.NoError(t, c.SendAsync(t.Context(), rsp1))
	require.NoError(t, c.SendAsync(t.Context(), deselect))
	require.True(t, c.SelectLostFromGeneration(gen))
	require.True(t, c.CommitSelectedOwingFromGeneration(gen, rsp2))
	require.NoError(t, c.WriteMessageNoReply(t.Context(), data))
	require.NoError(t, c.SendAsync(t.Context(), rsp2))
	takeTurns(t, c)

	require.Equal(t, frames(rsp1, deselect, rsp2, data), tr.writtenFrames())
	require.Empty(t, c.cur.Load().owed.list)
}

// TestSelectRsp_CommitDuringWriteDropsData covers a Select that commits while a data write is under way
// that found the link not Selected: letting the data through would put it ahead of the Select.rsp.
func TestSelectRsp_CommitDuringWriteDropsData(t *testing.T) {
	c, tr := newTestSendConn(t, NotSelectedState)
	c.testHookAfterWriteLock = func() {
		require.True(t, c.CommitSelectedOwingFromGeneration(c.CurrentGeneration(), mustSelectRsp(t, 1)))
	}

	require.ErrorIs(t, c.writeFrame(t.Context(), c.cur.Load(), dataMsg(t, 1)), ErrNotSelectedState)
	require.Empty(t, tr.writtenFrames())
}

// TestSelectRsp_CanceledEnqueueIsForgotten proves a control message that never entered the send queue is not written by data.
func TestSelectRsp_CanceledEnqueueIsForgotten(t *testing.T) {
	c, _ := newTestSendConn(t, SelectedState)
	e := c.cur.Load()
	for len(e.sendCh) < cap(e.sendCh) {
		e.sendCh <- &sendRequest{msg: dataMsg(t, 1)}
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.ErrorIs(t, c.SendAsync(ctx, mustSelectRsp(t, 1)), context.Canceled)
	require.Empty(t, e.owed.list)
}

// TestSelectRsp_WriteFailureFailsData proves data is not written behind a response that did not reach the wire.
func TestSelectRsp_WriteFailureFailsData(t *testing.T) {
	c, tr, rsp := newSelectResponder(t)
	broken := errors.New("broken")

	var attempts [][]byte
	tr.writeFn = func(_ context.Context, _ net.Conn, bufs net.Buffers) error {
		var frame []byte
		for _, b := range bufs {
			frame = append(frame, b...)
		}
		attempts = append(attempts, frame)

		return broken
	}

	require.ErrorIs(t, c.WriteMessageNoReply(t.Context(), dataMsg(t, 1)), broken)
	require.Equal(t, frames(rsp), attempts)
}
