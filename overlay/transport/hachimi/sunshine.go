package hachimi

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net"
	"sync/atomic"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	"github.com/sagernet/sing/common/buf"
)

const (
	ObfsTypeSunshine = "sunshine"

	sunshineSize      = 1392               // UDP payload, including the prefix
	sunshinePrefix    = 12 + 4 + 16        // IV, frame number, GCM tag
	sunshineOverhead  = sunshinePrefix + 2 // encrypted QUIC length
	sunshineMaxPacket = sunshineSize - sunshineOverhead
)

var _ quic.PacketCodec = (*sunshineCodec)(nil)

// A frame carries exactly one QUIC datagram. Both directions use the video
// layout, even for ACKs. Never queue, split or coalesce packets here.
type sunshineCodec struct {
	send, receive sunshineKeys
	start         [11]byte
	counter       atomic.Uint64
}

func newSunshineCodec(password string, server bool) *sunshineCodec {
	tx, rx := "client", "server"
	if server {
		tx, rx = rx, tx
	}
	c := new(sunshineCodec)
	rand.Read(c.start[:])
	c.send.root = sunshineRoot(password, tx)
	c.receive.root = sunshineRoot(password, rx)
	return c
}

func configureSunshine(config *quic.Config, cc *congestion.Options) {
	// PMTUD cannot grow the inner packet beyond the fixed envelope. The
	// Chrome parrot may choose a smaller starting size, which also fits.
	if config.InitialPacketSize == 0 || config.InitialPacketSize > sunshineMaxPacket {
		config.InitialPacketSize = sunshineMaxPacket
	}
	config.DisablePathMTUDiscovery = true
	cc.FixedDatagramSize = sunshineSize
}

func sunshineRoot(password, direction string) [32]byte {
	mac := hmac.New(sha256.New, []byte(password))
	mac.Write([]byte("hachimi/sunshine/v1/" + direction))
	return [32]byte(mac.Sum(nil))
}

// Each sender starts at a random 88-bit IV base, including on restart.
// The low 24 bits of the frame number are the packet's offset in a key
// epoch. Subtracting them recovers the epoch's first IV even after loss,
// reordering or frame number wrap. Thus each AES key sees at most 2^24
// different nonces per sender. The final 'V' byte never changes.
type sunshineEpoch struct {
	base [11]byte
	aead cipher.AEAD
}

type sunshineKeys struct {
	root [32]byte
	last atomic.Pointer[sunshineEpoch]
}

func (k *sunshineKeys) epoch(header []byte) (*sunshineEpoch, error) {
	base := [11]byte(header)
	offset := binary.LittleEndian.Uint32(header[12:16]) & 0xffffff
	binary.LittleEndian.PutUint64(base[:], binary.LittleEndian.Uint64(base[:])-uint64(offset))
	if cached := k.last.Load(); cached != nil && cached.base == base {
		return cached, nil
	}
	mac := hmac.New(sha256.New, k.root[:])
	mac.Write(base[:])
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &sunshineEpoch{base, aead}, nil
}

func (c *sunshineCodec) Encode(b []byte, write func([]byte) error) error {
	if len(b) == 0 || len(b) > sunshineMaxPacket {
		return errors.New("sunshine: invalid QUIC datagram size")
	}
	// Seal appends its tag; reserve scratch space for it after the wire bytes.
	buffer := buf.NewSize(sunshineSize + 16)
	defer buffer.Release()
	out := buffer.Extend(sunshineSize + 16)
	n := c.counter.Add(1)
	copy(out, c.start[:])
	binary.LittleEndian.PutUint64(out, binary.LittleEndian.Uint64(c.start[:])+n)
	out[11] = 'V'
	binary.LittleEndian.PutUint32(out[12:16], uint32(n))
	epoch, err := c.send.epoch(out)
	if err != nil {
		return err
	}
	if c.send.last.Load() != epoch {
		c.send.last.Store(epoch)
	}
	binary.LittleEndian.PutUint16(out[sunshinePrefix:], uint16(len(b)))
	copy(out[sunshineOverhead:], b)
	clear(out[sunshineOverhead+len(b) : sunshineSize])
	body := out[sunshinePrefix:sunshineSize]
	sealed := epoch.aead.Seal(body[:0], out[:12], body, out[12:16])
	copy(out[16:sunshinePrefix], sealed[len(body):])
	return write(out[:sunshineSize:sunshineSize])
}

func (c *sunshineCodec) Decode(b []byte, _ net.Addr) ([]byte, bool) {
	if len(b) != sunshineSize || b[11] != 'V' {
		return nil, false
	}
	epoch, err := c.receive.epoch(b)
	if err != nil {
		return nil, false
	}
	// Open expects ciphertext || tag. Rotate in place, without depending on
	// spare receive capacity or touching the IV and authenticated frame word.
	tag := [16]byte(b[16:sunshinePrefix])
	sealed := b[16:]
	end := copy(sealed, b[sunshinePrefix:])
	copy(sealed[end:], tag[:])
	plain, err := epoch.aead.Open(sealed[:0], b[:12], sealed, b[12:16])
	if err != nil {
		return nil, false
	}
	if c.receive.last.Load() != epoch {
		c.receive.last.Store(epoch)
	}
	n := int(binary.LittleEndian.Uint16(plain))
	if n == 0 || n > sunshineMaxPacket {
		return nil, false
	}
	return plain[2 : 2+n], true
}

func (*sunshineCodec) Overhead() int        { return sunshineOverhead }
func (*sunshineCodec) MaxDatagramSize() int { return sunshineSize }
func (*sunshineCodec) OneToOne() bool       { return true }
