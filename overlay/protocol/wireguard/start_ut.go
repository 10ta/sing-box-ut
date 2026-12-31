package wireguard

// startsBeforeInbounds reports whether the interface has to exist before the
// inbounds start: one of them may name it in bind_interface, and upstream
// only creates it after they all run. A peer given by domain waits for DNS,
// which is not ready that early.
func (w *Endpoint) startsBeforeInbounds() bool {
	if !w.system {
		return false
	}
	for _, peer := range w.peers {
		if peer.address.IsDomain() {
			return false
		}
	}
	return true
}

func (w *Endpoint) isActive() bool {
	w.stateAccess.Lock()
	defer w.stateAccess.Unlock()
	return w.active
}
