package hachimi

import (
	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	qtls "github.com/sagernet/sing-quic"
)

// What an application does not read keeps its credit, of its stream and of the
// connection. A paused download takes up a whole stream window, and quic-go
// renews the credit of the connection once a quarter of it has been read: more
// than three quarters unread end the credit of every stream. So a connection
// that is to survive n paused streams needs a window of n / 0.75 of theirs;
// 6 holds for four.
const connWindowStreams = 6

// applyQUICOptions sets the options and, unless they name one, a connection
// window that suits the stream window.
func applyQUICOptions(config *quic.Config, options qtls.QUICOptions) {
	qtls.ApplyQUICOptions(config, options)
	if options.ConnectionReceiveWindow == 0 {
		window := connWindowStreams * config.MaxStreamReceiveWindow
		config.InitialConnectionReceiveWindow, config.MaxConnectionReceiveWindow = window, window
	}
}

// writing counts the Write calls under way on the connection, +1 as one begins
// and -1 as it ends: a sender that may send while one waits lacks credit.
func (w *connWatch) writing(change int) {
	if w == nil {
		return
	}
	w.writesAccess.Lock()
	defer w.writesAccess.Unlock()
	w.writes += change
	w.noteWrites()
}

// noteWrites tells the current sender; writesAccess is held.
func (w *connWatch) noteWrites() {
	if box := w.sender.Load(); box != nil {
		congestion.SetWriting(box.cc, w.writes > 0)
	}
}
