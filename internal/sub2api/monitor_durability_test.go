package sub2api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	"tosub2-go-port/internal/privatefile"
)

func TestMonitorConfigurePublishesOnlyMatchingPersistedPolicy(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		t.Run(map[bool]string{false: "rejected", true: "uncertain"}[uncertain], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "monitor.json")
			initial := MonitorConfig{BaseURL: "https://old.example", GroupIDs: []int{1}, Enabled: false, Cooldown: time.Minute, CooldownConfigured: true}
			service := NewMonitorService(New(Config{BaseURL: initial.BaseURL, APIKey: "old"}), initial, MonitorHooks{}, path)
			if err := service.Save(); err != nil {
				t.Fatal(err)
			}
			old := service.Configuration()
			service.State.Permanent["owner@example.test"] = "blocked"
			failure := errors.New("fixture write rejected")
			service.stateWriter = func(ctx context.Context, path string, data []byte) error {
				if uncertain {
					if err := privatefile.Write(ctx, path, data); err != nil {
						return err
					}
					return privatefile.ErrDurabilityUncertain
				}
				return failure
			}
			next := old
			next.BaseURL = "https://new.example"
			next.GroupIDs = []int{2}
			next.Enabled = true
			client := New(Config{BaseURL: next.BaseURL, APIKey: "new"})
			err := service.Configure(client, next, MonitorHooks{})
			if err == nil {
				t.Fatal("failed persistence reported saved")
			}
			if uncertain {
				if !errors.Is(err, privatefile.ErrDurabilityUncertain) || service.Configuration().BaseURL != next.BaseURL || service.Client != client {
					t.Fatal("visible replacement differs from active policy", err)
				}
			} else if !errors.Is(err, failure) || !reflect.DeepEqual(service.Configuration(), old) || service.Client == client || service.State.Permanent["owner@example.test"] != "blocked" {
				t.Fatal("rejected policy changed active configuration", err)
			}
			readback := NewMonitorService(nil, MonitorConfig{}, MonitorHooks{}, path).Configuration()
			if readback.BaseURL != service.Configuration().BaseURL || !reflect.DeepEqual(readback.GroupIDs, service.Configuration().GroupIDs) || readback.Enabled != service.Configuration().Enabled {
				t.Fatal("disk and active policy diverged")
			}
			data, err := os.ReadFile(path)
			if err != nil || len(data) == 0 {
				t.Fatal(err)
			}
		})
	}
}
