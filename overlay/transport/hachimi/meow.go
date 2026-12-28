package hachimi

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"sync/atomic"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	"github.com/sagernet/sing/common/buf"
)

const (
	ObfsTypeMeow = "meow"

	meowMaxDatagram = 1392 // UDP payload limit, not a padding target
	meowSaltSize    = 16
	meowHeader      = meowSaltSize + 4 // key salt and packet sequence
	meowOverhead    = meowHeader + 16  // GCM authentication tag
	meowMaxPacket   = meowMaxDatagram - meowOverhead
	meowKeyPackets  = 1 << 24
	meowClient      = "hachimi/meow/v1/client"
	meowServer      = "hachimi/meow/v1/server"
)

var _ quic.PacketCodec = (*meowCodec)(nil)

func configureMeow(config *quic.Config, cc *congestion.Options, adaptive bool) {
	cc.DatagramOverhead = meowOverhead
	config.EnableStreamResetPartialDelivery = true // interrupt_ut.go
	if adaptive {
		// Preserve explicit, platform and path-selection PMTUD restrictions.
		config.InitialPacketSize = meowMinPacket
		return
	}
	if config.InitialPacketSize == 0 || config.InitialPacketSize > meowMaxPacket {
		config.InitialPacketSize = meowMaxPacket
	}
	// The transport's PMTUD ceiling is higher than our datagram limit.
	config.DisablePathMTUDiscovery = true
}

type meowKey struct {
	salt [meowSaltSize]byte
	aead cipher.AEAD
}

// One codec per transport (including candidate paths). A listener can serve
// many senders: cache only authenticated keys and bound memory independently
// of the number of clients. Cache collisions affect performance, not decoding.
type meowCodec struct {
	secret []byte
	tx, rx string
	mu     sync.Mutex
	send   *meowKey
	next   uint32
	recv   [64]atomic.Pointer[meowKey]
}

func newMeowCodec(password string, server bool) *meowCodec {
	c := &meowCodec{secret: []byte(password), tx: meowClient, rx: meowServer}
	if server {
		c.tx, c.rx = c.rx, c.tx
	}
	return c
}

func (c *meowCodec) key(salt [meowSaltSize]byte, direction string) (*meowKey, error) {
	key, err := hkdf.Key(sha256.New, c.secret, salt[:], direction, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &meowKey{salt: salt, aead: aead}, nil
}

// Reserve a nonce before sealing. Never reuse a sequence after a failed
// write. The lock does not cover packet encryption or socket I/O.
func (c *meowCodec) reserve() (*meowKey, uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.send == nil || c.next >= meowKeyPackets {
		var salt [meowSaltSize]byte
		rand.Read(salt[:])
		k, err := c.key(salt, c.tx)
		if err != nil {
			return nil, 0, err
		}
		c.send, c.next = k, 0
	}
	seq := c.next
	c.next++
	return c.send, seq, nil
}

func (c *meowCodec) Encode(b []byte, write func([]byte) error) error {
	if len(b) == 0 || len(b) > meowMaxPacket {
		return errors.New("meow: invalid QUIC datagram size")
	}
	key, seq, err := c.reserve()
	if err != nil {
		return err
	}
	buffer := buf.NewSize(meowOverhead + len(b))
	defer buffer.Release()
	out := buffer.Extend(meowOverhead + len(b))
	header := out[:meowHeader]
	copy(header, key.salt[:])
	binary.BigEndian.PutUint32(header[meowSaltSize:], seq)
	// Nonce = last eight salt bytes followed by the sequence. Authenticate
	// the complete header. Seal directly into the pooled output buffer.
	key.aead.Seal(out[meowHeader:meowHeader], header[meowHeader-12:], b, header)
	return write(out[:len(out):len(out)])
}

func (c *meowCodec) Decode(b []byte, _ net.Addr) ([]byte, bool) {
	if len(b) <= meowOverhead || len(b) > meowMaxDatagram {
		return nil, false
	}
	header := b[:meowHeader]
	if binary.BigEndian.Uint32(header[meowSaltSize:]) >= meowKeyPackets {
		return nil, false
	}
	salt := [meowSaltSize]byte(header)
	slot := &c.recv[int(salt[0])%len(c.recv)]
	k := slot.Load()
	miss := k == nil || k.salt != salt
	if miss {
		var err error
		k, err = c.key(salt, c.rx)
		if err != nil {
			return nil, false
		}
	}
	sealed := b[meowHeader:]
	plain, err := k.aead.Open(sealed[:0], header[meowHeader-12:], sealed, header)
	if err != nil {
		return nil, false
	}
	if miss {
		slot.Store(k)
	}
	return plain, true
}

func (*meowCodec) Overhead() int        { return meowOverhead }
func (*meowCodec) MaxDatagramSize() int { return meowMaxDatagram }
func (*meowCodec) OneToOne() bool       { return true }
