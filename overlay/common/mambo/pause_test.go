package mambo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The log says how long a connection that did not last keeps others waiting.
func TestSessionPause(t *testing.T) {
	s := NewSession(0, 1460, func() uint32 { return 1 })
	require.Zero(t, s.Pause(0))
	_, verdict := s.Outbound(0, []byte{1})
	require.Equal(t, Held, verdict)
	require.Zero(t, s.Pause(0))
	require.Equal(t, TimedOut, s.Tick(handshakeTimeout))
	require.Equal(t, backoffFirst, s.Pause(handshakeTimeout))
	_, verdict = s.Outbound(handshakeTimeout+time.Second, []byte{1})
	require.Equal(t, DropBackoff, verdict)
	require.Zero(t, s.Pause(handshakeTimeout+backoffFirst))
	s.Restart(handshakeTimeout)
	require.Zero(t, s.Pause(handshakeTimeout))
}
