package hsmsss

import (
	"net"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/arloliu/go-secs/v2/secs2"
	"github.com/stretchr/testify/require"
)

// TestSelectRspOrder_PeerReadsResponseBeforeData runs an application that sends as soon as the passive side is Selected
// against a raw peer that selects.
// The first frame the peer reads must be the Select.rsp:
// until then it is not Selected, and it would answer data with a Reject.
//
// The sender spins on State instead of subscribing, because a state event arrives after the window this test is about.
// hsms/select_rsp_order_test.go forces the same order without a race.
func TestSelectRspOrder_PeerReadsResponseBeforeData(t *testing.T) {
	t.Parallel()

	for i := range 20 { // the window is a few microseconds; without the ordering most rounds hit it
		port := freeLoopbackPort(t)
		sut := newEndpoint(t, port, false, nil)
		require.NoError(t, sut.conn.Open(t.Context(), hsms.OpenBackground))

		sent := make(chan error, 1)
		go func() {
			for sut.conn.State() != hsms.SelectedState {
				if t.Context().Err() != nil {
					return
				}
				runtime.Gosched()
			}
			_, err := sut.conn.SendDataMessage(t.Context(), 6, 11, false, secs2.A("event"))
			sent <- err
		}()

		var peer net.Conn
		require.Eventually(t, func() bool {
			var err error
			peer, err = net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)

			return err == nil
		}, 5*time.Second, 5*time.Millisecond)

		_, err := peer.Write(buildControlFrame(byte(hsms.SelectReqType), 0, [4]byte{0, 0, 0, 1}))
		require.NoError(t, err)

		first, err := peerReadFrame(peer, 5*time.Second)
		require.NoError(t, err)
		require.Equal(t, byte(hsms.SelectRspType), first[5], "round %d: the first frame must be the Select.rsp", i)
		require.Equal(t, byte(hsms.SelectStatusSuccess), first[3])

		second, err := peerReadFrame(peer, 5*time.Second)
		require.NoError(t, err)
		require.Equal(t, byte(hsms.DataMsgType), second[5], "round %d: the data must follow", i)
		require.NoError(t, <-sent)

		closeEndpoint(t, sut)
		_ = peer.Close()
	}
}
