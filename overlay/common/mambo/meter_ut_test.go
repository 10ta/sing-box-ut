package mambo

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/common/mambo/mimictest"
	"github.com/sagernet/sing/common/logger"

	"github.com/stretchr/testify/require"
)

// meterLog keeps the meter's lines.
type meterLog struct {
	logger.Logger
	access sync.Mutex
	lines  []string
}

func (l *meterLog) Info(args ...any) {
	if line := fmt.Sprint(args...); strings.HasPrefix(line, "mambo_meter ") {
		l.access.Lock()
		defer l.access.Unlock()
		l.lines = append(l.lines, line)
	}
}

func (l *meterLog) with(text string) (lines []string) {
	l.access.Lock()
	defer l.access.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, text) {
			lines = append(lines, line)
		}
	}
	return lines
}

var meterPair = regexp.MustCompile(`(\w+)=(\d+)/(\d+)`)

// balanced checks that the line accounts for every datagram and byte.
func balanced(t *testing.T, line string) {
	t.Helper()
	var requested, rest localCount
	pairs := meterPair.FindAllStringSubmatch(line, -1)
	require.Len(t, pairs, 10, line)
	for _, pair := range pairs {
		var v localCount
		_, err := fmt.Sscanf(pair[2]+" "+pair[3], "%d %d", &v.packets, &v.bytes)
		require.NoError(t, err)
		if pair[1] == "req" {
			requested = v
			continue
		}
		rest.packets += v.packets
		rest.bytes += v.bytes
	}
	require.Equal(t, requested, rest, line)
}

func newMetered(t *testing.T, mode string) (*memoryLink, *Conn, *meterLog) {
	t.Setenv(meterEnv, "1")
	log := &meterLog{Logger: logger.NOP()}
	l, conn := newLoggedLink(t, mode, log)
	require.NotNil(t, conn.meter)
	return l, conn, log
}

func (l *memoryLink) set(mode string, later time.Duration) {
	l.access.Lock()
	defer l.access.Unlock()
	l.mode = mode
	l.skew += later
}

func put(t *testing.T, conn *Conn, size int) {
	t.Helper()
	n, err := conn.Write(payload(size))
	require.NoError(t, err)
	require.Equal(t, size, n)
}

func TestMeterOff(t *testing.T) {
	t.Setenv(meterEnv, "")
	log := &meterLog{Logger: logger.NOP()}
	_, conn := newLoggedLink(t, "", log)
	require.Nil(t, conn.meter)
	echo(t, conn, payload(100))
	put(t, conn, 1461)
	require.NoError(t, conn.Close())
	require.Empty(t, log.with(""))
}

// Each way a datagram can go on a connection that is up, and after its end.
func TestMeterSend(t *testing.T) {
	l, conn, log := newMetered(t, "")
	echo(t, conn, payload(100)) // waits for the connection first: counted once
	echo(t, conn, payload(200))
	put(t, conn, 1461)
	l.set("failing", 0)
	put(t, conn, 10)
	l.set("narrow", 0)
	put(t, conn, 11)
	l.set("silent", 0)
	conn.access.Lock()
	conn.session.peerWindow = 5
	conn.access.Unlock()
	put(t, conn, 12)
	l.inbound <- received{tcp: mimictest.Wire{Src: l.remote, Dst: l.address, Flags: RST}.Bytes()}
	require.Eventually(t, func() bool {
		conn.access.Lock()
		defer conn.access.Unlock()
		return conn.session.State() == Idle
	}, 5*time.Second, time.Millisecond)
	put(t, conn, 13)
	require.NoError(t, conn.Close())
	_, err := conn.Write(payload(14))
	require.Error(t, err)
	require.NoError(t, conn.Close())

	final := log.with("final=true")
	require.Len(t, final, 1, "one last line, written before Close returns")
	balanced(t, final[0])
	require.Contains(t, final[0], " req=7/1807 submit=2/300 pending=0/0 mtu=2/1472 full=0/0 window=1/12 backoff=1/13 expired=0/0 abandoned=0/0 senderr=1/10 ")
}

// Datagrams that wait for a connection that does not come up.
func TestMeterHeld(t *testing.T) {
	l, conn, log := newMetered(t, "silent")
	for range maxHeld + 2 {
		put(t, conn, 10)
	}
	l.set("silent", maxHeldAge+100*time.Millisecond)
	put(t, conn, 20)
	l.set("silent", 2*time.Second)
	require.Eventually(t, func() bool { return len(log.with("final=false")) > 0 }, 5*time.Second, time.Millisecond)
	line := log.with("final=false")[0]
	balanced(t, line)
	require.Contains(t, line, " req=67/680 submit=0/0 pending=1/20 mtu=0/0 full=2/20 window=0/0 backoff=0/0 expired=64/640 abandoned=0/0 senderr=0/0 ")

	l.set("silent", time.Minute) // a sleep: the connection starts again, what waited is gone
	require.Eventually(t, func() bool {
		conn.access.Lock()
		defer conn.access.Unlock()
		return len(conn.session.held) == 0
	}, 5*time.Second, time.Millisecond)
	put(t, conn, 30)
	require.NoError(t, conn.Close())
	final := log.with("final=true")
	require.Len(t, final, 1)
	balanced(t, final[0])
	require.Contains(t, final[0], " req=68/710 ")
	require.Contains(t, final[0], " pending=0/0 ")
	require.Contains(t, final[0], " abandoned=2/50 ")
}

func TestMeterReceive(t *testing.T) {
	l, conn, log := newMetered(t, "")
	echo(t, conn, payload(10))
	l.access.Lock()
	merged := append(bytes.Clone(l.peer.Send(payload(1300))), l.peer.Send(payload(700))[HeaderLen:]...)
	var segments [][]byte
	for range receiveQueue + 5 {
		segments = append(segments, l.peer.Send(payload(20)))
	}
	l.access.Unlock()
	l.inbound <- received{tcp: merged, verified: true}
	l.inbound <- received{tcp: make([]byte, HeaderLen)}
	for _, segment := range segments {
		l.inbound <- received{tcp: segment}
	}
	require.Eventually(t, func() bool { return conn.meter.arrived[rxFull].Load() == 5 }, 10*time.Second, time.Millisecond)
	require.NoError(t, conn.Close())
	final := log.with("final=true")
	require.Len(t, final, 1)
	require.Contains(t, final[0], fmt.Sprintf(" rx_enq=%d rx_full=5 rx_merge=1 rx_bad=1", receiveQueue+1))
}

// Close at any moment: what Write took is accounted for, and nothing else.
func TestMeterConcurrentUse(t *testing.T) {
	_, conn, log := newMetered(t, "")
	var group sync.WaitGroup
	var taken atomic.Int64
	for range 4 {
		group.Go(func() {
			for range 900 { // the link holds 4096
				if _, err := conn.Write(payload(500)); err != nil {
					return
				}
				taken.Add(1)
			}
		})
	}
	group.Go(func() {
		buffer := make([]byte, 2048)
		for {
			if _, err := conn.Read(buffer); err != nil {
				return
			}
		}
	})
	require.Eventually(t, func() bool { return taken.Load() > 300 }, 5*time.Second, 100*time.Microsecond)
	require.NoError(t, conn.Close())
	final := log.with("final=true")
	group.Wait()
	require.Len(t, final, 1)
	balanced(t, final[0])
	require.Contains(t, final[0], fmt.Sprintf(" req=%d/%d ", taken.Load(), 500*taken.Load()))
}
