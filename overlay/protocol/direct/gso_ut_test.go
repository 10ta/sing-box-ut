package direct

import (
	"context"
	"net"
	"testing"

	"github.com/sagernet/sing-box/common/listener"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing/common/bufio"
	M "github.com/sagernet/sing/common/metadata"
)

func TestBatchWriterWithoutGSO(t *testing.T) {
	l := listener.New(listener.Options{Context: context.Background(), Logger: log.NewNOPFactory().Logger()})
	conn, err := l.ListenUDP()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	writer := &directPacketWriter{bufio.NewPacketConn(conn), M.SocksaddrFromNet(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9})}
	t.Setenv("QUIC_GO_DISABLE_GSO", "false")
	_, before := writer.CreatePacketBatchWriter()
	t.Setenv("QUIC_GO_DISABLE_GSO", "true")
	if _, created := writer.CreatePacketBatchWriter(); created {
		t.Fatal("still sends batches")
	}
	t.Setenv("QUIC_GO_DISABLE_GSO", "")
	if _, created := writer.CreatePacketBatchWriter(); created != before {
		t.Fatal("changed without the variable")
	}
}
