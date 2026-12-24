package protocol

import (
	"io"

	"github.com/sagernet/quic-go/quicvarint"
	"github.com/sagernet/sing/common/buf"
	E "github.com/sagernet/sing/common/exceptions"
)

const (
	// HeaderSplit marks one of the two connections of a split client. In the
	// request: the direction ("upload" or "download"), a space and the ID the
	// two share. In the response, any value: the server supports it.
	HeaderSplit = "Hachimi-Split"

	// FrameTypeDownloadRequest opens a stream of the download connection.
	FrameTypeDownloadRequest = 0x402
)

// DownloadRequest format:
// 0x402 (QUIC varint)
// ID of the stream on the upload connection (QUIC varint)
// Padding length (QUIC varint)
// Padding (bytes)

func ReadDownloadRequest(r io.Reader) (streamID uint64, err error) {
	bReader := quicvarint.NewReader(r)
	streamID, err = quicvarint.Read(bReader)
	if err != nil {
		return 0, err
	}
	paddingLen, err := quicvarint.Read(bReader)
	if err != nil {
		return 0, err
	}
	if paddingLen > MaxPaddingLength {
		return 0, E.New("invalid padding length")
	}
	_, err = io.CopyN(io.Discard, r, int64(paddingLen))
	return streamID, err
}

func WriteDownloadRequest(streamID uint64) *buf.Buffer {
	padding := tcpRequestPadding.String()
	buffer := buf.NewSize(3*8 + len(padding))
	WriteUVariant(buffer, FrameTypeDownloadRequest)
	WriteUVariant(buffer, streamID)
	WriteUVariant(buffer, uint64(len(padding)))
	buffer.WriteString(padding)
	return buffer
}
