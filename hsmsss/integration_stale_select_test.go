package hsmsss

import (
	"testing"
	"time"

	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/stretchr/testify/require"
)

// TestSelect_DeselectRightAfterStaysNotSelected runs a peer that sends a Select.req and a Deselect.req in one write, over and over.
// Each round must leave the link not Selected, so the Select.req of the next round is accepted again.
//
// hsms/supervisor_test.go forces the order this test races for.
func TestSelect_DeselectRightAfterStaysNotSelected(t *testing.T) {
	t.Parallel()

	port := freeLoopbackPort(t)
	sut := newEndpoint(t, port, false, []Option{WithConnectionOption(hsms.WithT7(30 * time.Second))})
	require.NoError(t, sut.conn.Open(t.Context(), hsms.OpenBackground))
	defer closeEndpoint(t, sut)

	peer := dialPassive(t, port)
	defer func() { _ = peer.Close() }()

	for i := range 500 {
		pair := buildControlFrame(byte(hsms.SelectReqType), 0, [4]byte{1, 0, byte(i >> 8), byte(i)})
		pair = append(pair, buildControlFrame(byte(hsms.DeselectReqType), 0, [4]byte{2, 0, byte(i >> 8), byte(i)})...)
		_, err := peer.Write(pair)
		require.NoError(t, err)

		for _, want := range []hsms.MsgType{hsms.SelectRspType, hsms.DeselectRspType} {
			rsp, err := peerReadFrame(peer, 5*time.Second)
			require.NoError(t, err)
			require.Equal(t, byte(want), rsp[5], "round %d", i)
			require.Zero(t, rsp[3], "round %d: response type %d must report success", i, want)
		}
	}
}
