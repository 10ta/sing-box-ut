package listener

import (
	"errors"
	"os"
	"testing"

	"github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

type batchSizes struct {
	sizes []int
	errs  map[int]error // by call
}

func (w *batchSizes) WritePacketBatch(buffers []*buf.Buffer, destinations []M.Socksaddr) error {
	defer buf.ReleaseMulti(buffers)
	if len(buffers) != len(destinations) {
		return os.ErrInvalid
	}
	w.sizes = append(w.sizes, len(buffers))
	return w.errs[len(w.sizes)]
}

func TestOneByOne(t *testing.T) {
	packets := func() (buffers []*buf.Buffer) {
		for range 4 {
			buffers = append(buffers, buf.As([]byte("same length")))
		}
		return
	}
	broken := errors.New("broken")
	for _, test := range []struct {
		errs  map[int]error
		calls int
		want  error
	}{
		{nil, 4, nil},
		{map[int]error{2: N.ErrPacketTooBig}, 4, N.ErrPacketTooBig}, // the others still go
		{map[int]error{2: broken}, 2, broken},
	} {
		writer := &batchSizes{errs: test.errs}
		err := oneByOne{writer}.WritePacketBatch(packets(), make([]M.Socksaddr, 4))
		if !errors.Is(err, test.want) || len(writer.sizes) != test.calls {
			t.Fatalf("%v: %v after %v", test.errs, err, writer.sizes)
		}
		for _, size := range writer.sizes {
			if size != 1 {
				t.Fatal("still a batch: ", writer.sizes)
			}
		}
	}
	var _ N.PacketBatchWriter = oneByOne{}
}

func TestWithoutGSO(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "x": false, "true": true, "1": true} {
		t.Setenv("QUIC_GO_DISABLE_GSO", value)
		if withoutGSO() != want {
			t.Fatalf("%q", value)
		}
	}
}
