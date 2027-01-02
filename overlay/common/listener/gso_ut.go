package listener

import (
	"os"
	"strconv"

	"github.com/sagernet/sing/common/buf"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// withoutGSO says that what a UDP inbound sends has to leave packet by packet.
// Mimic rewrites what the kernel sends before it is split and cannot take
// several datagrams in one. The variable is quic-go's, which servers behind
// Mimic set for the same reason.
func withoutGSO() bool {
	disabled, err := strconv.ParseBool(os.Getenv("QUIC_GO_DISABLE_GSO"))
	return err == nil && disabled
}

// oneByOne never gives its writer two packets to merge.
type oneByOne struct {
	N.PacketBatchWriter
}

func (w oneByOne) WritePacketBatch(buffers []*buf.Buffer, destinations []M.Socksaddr) error {
	var tooBig error
	for i := range buffers {
		err := w.PacketBatchWriter.WritePacketBatch(buffers[i:i+1], destinations[i:i+1])
		if N.IsPacketTooBig(err) {
			tooBig = err
		} else if err != nil {
			buf.ReleaseMulti(buffers[i+1:])
			return E.Cause(err, "packet ", i+1, " of ", len(buffers))
		}
	}
	return tooBig
}
