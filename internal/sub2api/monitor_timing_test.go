package sub2api

import (
	"testing"
	"time"
)

func TestMonitorDurationDefaultsDistinguishExplicitZero(t *testing.T) {
	for _, tc := range []struct {
		name               string
		cfg                MonitorConfig
		interval, cooldown time.Duration
	}{
		{"omitted", MonitorConfig{}, 5 * time.Minute, 5 * time.Minute},
		{"explicit-zero", MonitorConfig{CooldownConfigured: true}, 5 * time.Minute, 0},
		{"positive-legacy-config", MonitorConfig{Interval: time.Second, Cooldown: time.Hour}, time.Second, time.Hour},
		{"negative-fallback", MonitorConfig{Interval: -time.Second, Cooldown: -time.Second, CooldownConfigured: true}, 5 * time.Minute, 5 * time.Minute},
		{"interval-below-minimum", MonitorConfig{Interval: 30 * time.Millisecond}, 5 * time.Minute, 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			monitor := NewMonitorService(nil, tc.cfg, MonitorHooks{}, "")
			assert := func() {
				t.Helper()
				got := monitor.Configuration()
				if got.Interval != tc.interval || got.Cooldown != tc.cooldown || !got.CooldownConfigured {
					t.Fatalf("normalized interval/cooldown=%v/%v", got.Interval, got.Cooldown)
				}
			}
			assert()
			if err := monitor.Configure(nil, tc.cfg, MonitorHooks{}); err != nil {
				t.Fatal(err)
			}
			assert()
			if err := monitor.Configure(nil, monitor.Configuration(), MonitorHooks{}); err != nil {
				t.Fatal(err)
			}
			assert()
		})
	}
}
