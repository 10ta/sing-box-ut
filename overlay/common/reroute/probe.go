package reroute

import (
	"context"
	"encoding/binary"
	"math/rand/v2"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

const (
	DefaultProbes = 60
	MinProbes     = 20
	MaxProbes     = 200
	DefaultProbe  = "1.1.1.1:53"

	probeSpacing = 20 * time.Millisecond
	// After the last probe, answers still in flight get this long.
	probeLinger = time.Second
	// A probe is a DNS query for this name: small, cached by any resolver,
	// answered at once.
	probeName = "one.one.one.one"
)

// ParseProbe is a probe target: an IP address and a port.
func ParseProbe(target string) (M.Socksaddr, error) {
	if target == "" {
		target = DefaultProbe
	}
	address := M.ParseSocksaddr(target)
	if !address.IsIP() || address.Port == 0 {
		return M.Socksaddr{}, E.New("probe must be an IP address and a port, as ", DefaultProbe)
	}
	return address, nil
}

// NewProbe measures a route by its loss and round trip: probes DNS queries
// to target, one every probeSpacing, through the dialer's UDP. Over
// hysteria2 that is QUIC datagrams, which are never retransmitted, so the
// share of queries without an answer is the route's packet loss (both ways),
// and an answer's delay is one round trip with no retransmission in it. A
// URL test cannot tell loss apart: QUIC retransmits what is lost, and the
// request only ends a round trip later.
//
// This is how tsubasa tells its paths apart (each path carries probes and
// the peer reports what arrived); here the resolver behind the server
// answers instead, so the server needs no change.
//
// Samples is the number of probes, Failures those not answered, Median and
// P90 the answers' round trips; the score counts each percent of loss as
// 10 ms (loss penalty 1000), so one lost probe in 60 adds 17 ms, less than
// the default margin. A dialer whose UDP cannot be opened has every probe
// failed.
func NewProbe(target M.Socksaddr, probes int) Sampler {
	if probes < 1 {
		probes = DefaultProbes
	}
	return func(ctx context.Context, dialer N.Dialer) (Result, bool) {
		delays, ok := probe(ctx, dialer, target, probes)
		if !ok {
			return Result{}, false
		}
		return resultOf(delays, probes-len(delays), defaultLossPenalty), true
	}
}

func probe(ctx context.Context, dialer N.Dialer, target M.Socksaddr, probes int) ([]uint16, bool) {
	conn, err := dialer.DialContext(ctx, N.NetworkUDP, target)
	if err != nil {
		return nil, ctx.Err() == nil
	}
	var (
		access  sync.Mutex
		sent    = make(map[uint16]time.Time, probes)
		delays  = make([]uint16, 0, probes)
		allDone = make(chan struct{})
	)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buffer := make([]byte, 512)
		for {
			n, err := conn.Read(buffer)
			if err != nil {
				return
			}
			if n < 12 || buffer[2]&0x80 == 0 { // not a DNS response
				continue
			}
			id := binary.BigEndian.Uint16(buffer)
			access.Lock()
			sentAt, waiting := sent[id]
			if waiting {
				delete(sent, id)
				delays = append(delays, millisecondsOf(time.Since(sentAt)))
				if len(delays) == probes {
					close(allDone)
				}
			}
			access.Unlock()
		}
	}()
	base := uint16(rand.Uint32())
	ticker := time.NewTicker(probeSpacing)
	cancelled := false
	for i := range probes {
		if i > 0 {
			select {
			case <-ctx.Done():
				cancelled = true
			case <-ticker.C:
			}
			if cancelled {
				break
			}
		}
		id := base + uint16(i)
		access.Lock()
		sent[id] = time.Now()
		access.Unlock()
		_, _ = conn.Write(probeQuery(id)) // a failed write is a lost probe
	}
	ticker.Stop()
	if !cancelled {
		timer := time.NewTimer(probeLinger)
		select {
		case <-ctx.Done():
			cancelled = true
		case <-allDone:
		case <-timer.C:
		}
		timer.Stop()
	}
	conn.Close()
	<-readDone
	if cancelled {
		return nil, false
	}
	access.Lock()
	defer access.Unlock()
	return delays, true
}

func millisecondsOf(delay time.Duration) uint16 {
	milliseconds := (delay + time.Millisecond/2) / time.Millisecond
	if milliseconds > 65535 {
		return 65535
	}
	return uint16(milliseconds)
}

// probeQuery is a DNS query for probeName's A record with id.
func probeQuery(id uint16) []byte {
	query := make([]byte, 12, 12+len(probeName)+6)
	binary.BigEndian.PutUint16(query[0:], id)
	query[2] = 0x01                          // recursion desired
	binary.BigEndian.PutUint16(query[4:], 1) // one question
	start := 0
	for i := 0; i <= len(probeName); i++ {
		if i == len(probeName) || probeName[i] == '.' {
			query = append(query, byte(i-start))
			query = append(query, probeName[start:i]...)
			start = i + 1
		}
	}
	query = append(query, 0, 0, 1, 0, 1) // root, type A, class IN
	return query
}
