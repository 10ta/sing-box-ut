package hachimi

import (
	"errors"

	"github.com/sagernet/quic-go"
	quicCongestion "github.com/sagernet/quic-go/congestion"
)

const meowMinPacket = 1200 // QUIC Initial minimum, before Meow framing

func validateAdaptiveMTU(password string, initial int, chrome bool) error {
	switch {
	case password == "":
		return errors.New("adaptive_mtu requires meow")
	case initial != 0:
		return errors.New("meow: adaptive_mtu cannot be combined with initial_packet_size")
	case chrome:
		return errors.New("meow: adaptive_mtu requires disable_chrome_parrot: true (Chrome overrides the Initial size)")
	}
	return nil
}

// The pinned QUIC library computes the DPLPMTUD ceiling as MaxPacketBufferSize
// minus PacketCodec.Overhead(). MaxDatagramSize only sizes the receive buffer.
// Reserve the unused part of QUIC's buffer too, so a probe can never exceed
// the v1 encoder's 1356-byte input limit. This is not wire overhead: the
// congestion controller still counts exactly 36 bytes for each datagram.
type boundedMeowCodec struct{ *meowCodec }

func (*boundedMeowCodec) Overhead() int {
	return int(quicCongestion.MaxPacketBufferSize) - meowMaxPacket
}

func meowTransportCodec(password string, server, adaptive bool) quic.PacketCodec {
	codec := newMeowCodec(password, server)
	if adaptive {
		return &boundedMeowCodec{codec}
	}
	return codec
}
