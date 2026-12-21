package hachimi

import (
	"fmt"
	"time"

	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	E "github.com/sagernet/sing/common/exceptions"
)

// congestionOptions checks max_mbps, queue_target and experimental_congestion
// and builds the controller settings of an inbound or outbound.
func congestionOptions(maxMbps int, queueTarget time.Duration, experimental *option.HachimiExperimentalCongestion) (congestion.Options, error) {
	if maxMbps < 0 {
		return congestion.Options{}, E.New("max_mbps: must not be negative")
	}
	if queueTarget != 0 && (queueTarget < time.Millisecond || queueTarget > time.Second) {
		return congestion.Options{}, E.New("queue_target: between 1ms and 1s")
	}
	options := congestion.Options{
		Limiter:     congestion.NewRateLimiter(uint64(maxMbps) * mbpsToBytes),
		QueueTarget: queueTarget,
	}
	if experimental == nil {
		return options, nil
	}
	e := experimental
	options.StreamStartup = e.StreamStartup
	for _, check := range []struct {
		name     string
		value    float64
		min, max float64
	}{
		{"brake_queue_share", e.BrakeQueueShare, 0, 1},
		{"cwnd_gain", e.CwndGain, 1, 3},
		{"ack_height_max_bdp", e.AckHeightMaxBDP, 0, 1},
		{"loss_max_rate", e.LossMaxRate, 0, 0.5},
		{"knee_min_extra_loss", e.KneeMinExtraLoss, 0, 0.5},
	} {
		// 0 keeps the default.
		if check.value != 0 && (check.value < check.min || check.value > check.max) {
			return congestion.Options{}, E.New(fmt.Sprintf("experimental_congestion.%s: between %g and %g", check.name, check.min, check.max))
		}
	}
	brakeQueueMin := time.Duration(e.BrakeQueueMin)
	if brakeQueueMin < 0 || brakeQueueMin > time.Second {
		return congestion.Options{}, E.New("experimental_congestion.brake_queue_min: between 0 and 1s")
	}
	if e.BrakeMaxBackoff < 0 || e.BrakeMaxBackoff > 1024 || e.KneeMaxBackoff < 0 || e.KneeMaxBackoff > 1024 {
		return congestion.Options{}, E.New("experimental_congestion: backoffs between 0 and 1024 cycles")
	}
	options.Tuning = congestion.Tuning{
		BrakeQueueShare:         e.BrakeQueueShare,
		BrakeQueueMin:           brakeQueueMin,
		BrakeMaxBackoff:         e.BrakeMaxBackoff,
		CwndGain:                e.CwndGain,
		AckHeightMaxBDP:         e.AckHeightMaxBDP,
		LossMaxRate:             e.LossMaxRate,
		KneeMinExtraLoss:        e.KneeMinExtraLoss,
		KneeMaxBackoff:          e.KneeMaxBackoff,
		DisableBrake:            e.DisableBrake,
		DisableLossCompensation: e.DisableLossCompensation,
		DisableKnee:             e.DisableKnee,
	}
	return options, nil
}
