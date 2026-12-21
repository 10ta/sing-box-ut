package hachimi

import (
	"testing"
	"time"

	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json/badoption"
)

func TestCongestionOptions(t *testing.T) {
	ok := []*option.HachimiExperimentalCongestion{
		nil,
		{},
		{BrakeQueueShare: 0.2, BrakeQueueMin: badoption.Duration(5 * time.Millisecond), CwndGain: 2, DisableKnee: true},
	}
	for _, e := range ok {
		if _, err := congestionOptions(50, 30*time.Millisecond, e); err != nil {
			t.Errorf("%+v: %v", e, err)
		}
	}
	bad := []*option.HachimiExperimentalCongestion{
		{BrakeQueueShare: -0.1},
		{BrakeQueueShare: 1.5},
		{CwndGain: 0.5},
		{LossMaxRate: 0.9},
		{BrakeQueueMin: badoption.Duration(-time.Millisecond)},
		{KneeMaxBackoff: -1},
	}
	for _, e := range bad {
		if _, err := congestionOptions(0, 0, e); err == nil {
			t.Errorf("%+v: accepted", e)
		}
	}
	for _, target := range []time.Duration{time.Microsecond, 2 * time.Second, -time.Millisecond} {
		if _, err := congestionOptions(0, target, nil); err == nil {
			t.Errorf("queue_target %v: accepted", target)
		}
	}
	if _, err := congestionOptions(-1, 0, nil); err == nil {
		t.Error("negative max_mbps: accepted")
	}
	options, err := congestionOptions(8, 10*time.Millisecond, &option.HachimiExperimentalCongestion{CwndGain: 2, StreamStartup: true})
	if err != nil || options.Limiter == nil || options.QueueTarget != 10*time.Millisecond || options.Tuning.CwndGain != 2 || !options.StreamStartup {
		t.Fatalf("settings not carried over: %+v, %v", options, err)
	}
}
