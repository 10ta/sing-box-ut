package direct

import (
	"os"
	"strconv"
)

// withoutGSO says that replies to the clients of an inbound have to leave one
// by one. Mimic rewrites what the kernel sends before it is split and cannot
// take several datagrams in one. The variable is quic-go's, which servers
// behind Mimic set for the same reason.
func withoutGSO() bool {
	disabled, err := strconv.ParseBool(os.Getenv("QUIC_GO_DISABLE_GSO"))
	return err == nil && disabled
}
