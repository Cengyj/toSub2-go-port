package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

// Every authoritative scalar and both policy slots are required. A missing
// switch is not an instruction to disable it, and a damaged document must
// never revive an independently enabled legacy policy.
func TestPoolMonitorUnifiedReviewRejectsPartialSnapshots(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	safetyInventoryPolicy(t, s, "cpa", true, true)
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
	original, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{"version", "revision", "target", "enabled", "excludedPlanTypes", "intervalMinutes", "cooldownMinutes",
		"inventoryTarget", "inventoryTargetRevision", "inventoryPolicies", "automationPolicies"}
	for _, target := range []string{"sub2api", "cpa"} {
		paths = append(paths, "inventoryPolicies."+target, "automationPolicies."+target)
		for _, key := range []string{"enabled", "cleanupEnabled", "refreshEnabled", "countEnabled", "quotaEnabled", "advanceEnabled", "preUploadReview", "sourcePreference", "preUploadReview.enabled", "preUploadReview.count", "preUploadReview.intervalSeconds"} {
			paths = append(paths, "inventoryPolicies."+target+"."+key)
		}
		for _, key := range []string{"autoReloginEnabled", "reloginFirst", "excludedPlanTypes", "cooldownMinutes"} {
			paths = append(paths, "automationPolicies."+target+"."+key)
		}
	}
	for _, path := range paths {
		fields := strings.Split(path, ".")
		for _, null := range []bool{false, true} {
			name := path + "/missing"
			if null {
				name = path + "/null"
			}
			t.Run(name, func(t *testing.T) {
				var parent map[string]any
				if err := json.Unmarshal(original, &parent); err != nil {
					t.Fatal(err)
				}
				value := parent
				for _, field := range fields[:len(fields)-1] {
					parent = parent[field].(map[string]any)
				}
				key := fields[len(fields)-1]
				if null {
					parent[key] = nil
				} else {
					delete(parent, key)
				}
				corrupt := writeSafetyDocument(t, s.poolMonitorFile(), value)
				s.initializePoolMonitor()
				if s.poolMonitorError == "" {
					t.Fatal("partial authority was accepted")
				}
				for _, target := range []string{"sub2api", "cpa"} {
					for _, inventory := range []bool{false, true} {
						if end, err := s.guardMonitor(t.Context(), target, inventory); err == nil {
							end()
							t.Fatal("damaged authority admitted an automatic task", target, inventory)
						}
					}
				}
				for _, id := range []string{"corrupt-authority-account", observationCredentialFixture} {
					if end, err := s.guardAutomaticObservation(t.Context(), id); err == nil || end != nil {
						if end != nil {
							end()
						}
						t.Fatal("damaged authority admitted an independent observation", id)
					}
				}
				if _, err := s.replenish.ExportPolicy("cpa"); !errors.Is(err, replenish.ErrPolicyUnreadable) {
					t.Fatal("damaged authority fell back to the enabled legacy policy", err)
				}
				after, err := os.ReadFile(s.poolMonitorFile())
				if err != nil || !bytes.Equal(corrupt, after) {
					t.Fatal("startup replaced damaged evidence", err)
				}
			})
		}
	}
}

func TestPoolMonitorUnifiedReviewRejectsIncompletePolicyRequests(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
	original, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"enabled", "cleanupEnabled", "refreshEnabled", "countEnabled", "quotaEnabled", "advanceEnabled"} {
		t.Run(key, func(t *testing.T) {
			payload, err := json.Marshal(pipelinePoolPolicyBody(t, s, "cpa", true))
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(payload, &body); err != nil {
				t.Fatal(err)
			}
			delete(body["inventoryPolicy"].(map[string]any), key)
			w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("omitted switch was interpreted as false: %d %s", w.Code, w.Body.String())
			}
			after, err := os.ReadFile(s.poolMonitorFile())
			if err != nil || !bytes.Equal(original, after) {
				t.Fatal("incomplete request changed saved policy", err)
			}
		})
	}
	// Retired fields are rejected even when sent with null values.
	t.Run("null-mode", func(t *testing.T) {
		body := pipelinePoolPolicyBody(t, s, "cpa", true)
		body["mode"] = nil
		w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
		after, err := os.ReadFile(s.poolMonitorFile())
		if w.Code != http.StatusBadRequest || err != nil || !bytes.Equal(original, after) {
			t.Fatal("accepted a retired mode field", w.Code, err)
		}
	})
}

func TestPoolMonitorUnifiedReviewRequiresOnlySelectedCPARevision(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", false))
	before := s.poolMonitor.clone()
	original, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, target string
		revision     any
		want         int
	}{
		{"missing-cpa-revision", "cpa", nil, http.StatusBadRequest},
		{"unsafe-cpa-revision", "cpa", int64(1 << 53), http.StatusBadRequest},
		{"stale-cpa-revision", "cpa", s.cpa.Revision - 1, http.StatusConflict},
		{"unrelated-cpa-revision", "sub2api", s.cpa.Revision, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := pipelinePoolPolicyBody(t, s, tc.target, false)
			if tc.revision == nil {
				delete(body, "cpaRevision")
			} else {
				body["cpaRevision"] = tc.revision
			}
			reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
			after, err := os.ReadFile(s.poolMonitorFile())
			if reply.Code != tc.want || err != nil || !bytes.Equal(original, after) || !reflect.DeepEqual(before, s.poolMonitor) {
				t.Fatalf("wrong revision handling for %s: got HTTP %d, want %d, read error %v", tc.target, reply.Code, tc.want, err)
			}
		})
	}
}

func TestPoolMonitorUnifiedReviewCorruptAuthorityNeverRevivesLegacyPolicy(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	safetyInventoryPolicy(t, s, "cpa", true, true)
	body := pipelinePoolPolicyBody(t, s, "cpa", true)
	p := body["inventoryPolicy"].(replenish.Policy)
	p.Enabled, p.CleanupEnabled, p.TargetCount = false, false, 83
	body["inventoryPolicy"] = p
	applyPoolV3(t, s, body)
	for _, raw := range []string{"{", "null", "{}", `{"version":2}`, `{"version":999,"enabled":true}`} {
		t.Run(raw, func(t *testing.T) {
			if err := os.WriteFile(s.poolMonitorFile(), []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			s.initializePoolMonitor()
			if s.poolMonitorError == "" {
				t.Fatal("corrupt authority did not pause automation")
			}
			if p, err := s.replenish.ExportPolicy("cpa"); !errors.Is(err, replenish.ErrPolicyUnreadable) {
				t.Fatalf("corrupt authority revived old policy: enabled=%t cleanup=%t count=%d error=%v", p.Enabled, p.CleanupEnabled, p.TargetCount, err)
			}
		})
	}
}

func TestPoolMonitorUnifiedReviewRejectsRequestFieldAliases(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	canonical, err := json.Marshal(pipelinePoolPolicyBody(t, s, "cpa", true))
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"version", "revision", "cpaRevision", "target", "enabled", "automationPolicy", "inventoryPolicy",
		"automationPolicy.autoReloginEnabled", "automationPolicy.excludedPlanTypes", "inventoryPolicy.sourcePreference",
		"inventoryPolicy.cleanupEnabled", "inventoryPolicy.preUploadReview.enabled"} {
		t.Run(path, func(t *testing.T) {
			fields := strings.Split(path, ".")
			var body map[string]any
			if err := json.Unmarshal(canonical, &body); err != nil {
				t.Fatal(err)
			}
			parent := body
			for _, field := range fields[:len(fields)-1] {
				parent = parent[field].(map[string]any)
			}
			key := fields[len(fields)-1]
			if _, ok := parent[key]; !ok {
				t.Fatal("canonical fixture omitted required field", path)
			}
			alias := strings.ToUpper(key[:1]) + key[1:]
			parent[alias] = parent[key]
			delete(parent, key)
			reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
			after, err := os.ReadFile(s.poolMonitorFile())
			if reply.Code != http.StatusBadRequest || err != nil || !bytes.Equal(before, after) {
				t.Fatal("case alias replaced a required field", reply.Code, err)
			}
		})
	}
}

func TestPoolMonitorUnifiedReviewRejectsNestedPolicyAliases(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", true))
	original, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	aliases := map[string]map[string]string{
		"inventoryPolicies":  {"enabled": "Enabled", "cleanupEnabled": "CleanupEnabled", "refreshEnabled": "RefreshEnabled"},
		"automationPolicies": {"autoReloginEnabled": "AutoReloginEnabled", "reloginFirst": "ReloginFirst"},
	}
	for _, target := range []string{"sub2api", "cpa"} {
		for container, fields := range aliases {
			for key, alias := range fields {
				t.Run(target+"/"+container+"/"+key, func(t *testing.T) {
					var value map[string]any
					if err := json.Unmarshal(original, &value); err != nil {
						t.Fatal(err)
					}
					policy := value[container].(map[string]any)[target].(map[string]any)
					policy[key], policy[alias] = false, true
					raw, err := json.Marshal(value)
					if err != nil {
						t.Fatal(err)
					}
					var parsed poolMonitorSettings
					if err := json.Unmarshal(raw, &parsed); err == nil {
						t.Fatal("two JSON spellings of a policy switch were accepted")
					}
				})
			}
		}
	}
}

func TestPoolMonitorUnifiedReviewWaitingWorkerKeepsItsLease(t *testing.T) {
	s, manager := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	body := repairAdmissionBody(t, s, "cpa")
	applyPoolV3(t, s, body)
	job, err := manager.Submit(jobs.Spec{ID: "unified-waiting", Email: "unified-waiting@example.invalid", ImportOnly: true,
		Input: map[string]any{"authorizationMethod": jobs.AuthorizationMethodChatGPT}})
	if err != nil {
		t.Fatal(err)
	}
	ref := queuePublicationChild(t, s, manager, job)
	waiting, finish, released := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var finishOnce sync.Once
	end := func() { finishOnce.Do(func() { close(finish) }) }
	t.Cleanup(func() {
		end()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := manager.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	manager.SetAutomaticChildGuard(func(ctx context.Context, got jobs.AutomationRef) (func(), error) {
		if got != ref {
			return nil, jobs.ErrAutomaticChildChanged
		}
		release, err := s.guardAccountMonitor(ctx, got.Target)
		if err != nil {
			return nil, err
		}
		return func() {
			current, _ := manager.Get(job.ID)
			if current.FinishedAt == nil || current.Status == jobs.StatusWaitingInput || current.Status == jobs.StatusRunning {
				t.Error("operation lease was released before the terminal commit")
			}
			release()
			close(released)
		}, nil
	})
	manager.SetRunner(func(ctx context.Context, _ *jobs.Job, emit func(jobs.JobEvent)) error {
		emit(jobs.JobEvent{Status: jobs.StatusWaitingInput, Stage: "email_otp", Prompt: "synthetic input required"})
		close(waiting)
		select {
		case <-finish:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	manager.Start()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("automatic worker did not reach input wait")
	}
	before, _ := manager.Get(job.ID)
	original, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	switchTarget := pipelinePoolPolicyBody(t, s, "sub2api", true)
	w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", switchTarget, s.token)
	after, _ := manager.Get(job.ID)
	file, readErr := os.ReadFile(s.poolMonitorFile())
	if w.Code != http.StatusConflict || !reflect.DeepEqual(before, after) || readErr != nil || !bytes.Equal(original, file) {
		t.Fatalf("waiting task or saved config changed on refusal: status=%d read=%v", w.Code, readErr)
	}
	select {
	case <-released:
		t.Fatal("save canceled the input wait")
	default:
	}
	end()
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("automatic worker failed to release after finishing")
	}
	applyPoolV3(t, s, switchTarget)
}

func TestPoolMonitorUnifiedReviewStaleInstanceCannotOverwriteOrRun(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	body := repairAdmissionBody(t, s, "cpa")
	applyPoolV3(t, s, body)
	stale := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(stale.Close)
	staleEdit := pipelinePoolPolicyBody(t, stale, "cpa", true)
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", true))
	authoritative, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	if end, err := stale.guardAccountMonitor(t.Context(), "cpa"); err == nil {
		end()
		t.Fatal("stale account snapshot admitted old automation")
	}
	if _, err := stale.replenish.ExportPolicy("cpa"); !errors.Is(err, replenish.ErrPolicyUnreadable) {
		t.Fatal("stale instance trusted old credential policy", err)
	}
	w := frontendRequest(stale, http.MethodPost, "/api/pool-monitor", staleEdit, stale.token)
	after, err := os.ReadFile(s.poolMonitorFile())
	if w.Code != http.StatusConflict || err != nil || !bytes.Equal(authoritative, after) {
		t.Fatal("stale instance overwrote the new authority", w.Code, err)
	}
	// An explicit restart adopts the same complete snapshot. Reading must not
	// recover an enabled legacy file or rewrite history while doing so.
	stale.initializePoolMonitor()
	if stale.poolMonitor.Target != "sub2api" || stale.poolMonitor.InventoryTarget != "sub2api" || stale.inventoryAutomaticAllowed("cpa") || !stale.inventoryAutomaticAllowed("sub2api") {
		t.Fatal("reinitialization did not adopt the committed target")
	}
	if _, err := stale.replenish.ExportPolicy("cpa"); err != nil {
		t.Fatal("confirmed snapshot could not read retained inactive policy", err)
	}
}

func TestPoolMonitorUnifiedReviewUnrelatedSaveKeepsInventoryReadsConsistent(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
	policy, err := s.replenish.ExportPolicy("cpa")
	if err != nil {
		t.Fatal(err)
	}
	selected, err := s.replenish.AutomaticTarget()
	if err != nil {
		t.Fatal(err)
	}
	// An unrelated account edit changes the authority's bytes. Independent
	// manual inventory work must see a confirmed snapshot, never a spurious
	// malformed-policy error between the rename and local publication.
	written, publish := make(chan struct{}), make(chan struct{})
	var publishOnce sync.Once
	finish := func() { publishOnce.Do(func() { close(publish) }) }
	t.Cleanup(finish)
	s.poolMonitorWrite = func(ctx context.Context, path string, data []byte) error {
		if err := privatefile.Write(ctx, path, data); err != nil {
			return err
		}
		close(written)
		<-publish
		return nil
	}
	request := pipelinePoolPolicyBody(t, s, "cpa", false)
	automation := request["automationPolicy"].(poolAutomationPolicy)
	automation.ReloginFirst = !automation.ReloginFirst
	request["automationPolicy"] = automation
	saved := make(chan *httptest.ResponseRecorder, 1)
	go func() { saved <- frontendRequest(s, http.MethodPost, "/api/pool-monitor", request, s.token) }()
	select {
	case <-written:
	case <-time.After(5 * time.Second):
		t.Fatal("save never reached the publication boundary")
	}
	type readResult struct {
		policy replenish.Policy
		err    error
	}
	read := make(chan readResult, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		p, err := s.replenish.ExportPolicy("cpa")
		read <- readResult{p, err}
	}()
	<-started
	var early *readResult
	select {
	case result := <-read:
		early = &result
	case <-time.After(30 * time.Millisecond):
	}
	finish()
	select {
	case result := <-saved:
		if result.Code != http.StatusOK {
			t.Fatalf("unrelated save failed: %d %s", result.Code, result.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("save deadlocked with independent policy read")
	}
	var result readResult
	if early != nil {
		result = *early
	} else {
		select {
		case result = <-read:
		case <-time.After(5 * time.Second):
			t.Fatal("independent policy read did not finish after publication")
		}
	}
	expectedPolicy := policy
	// A complete v3 transaction advances the selected inventory policy's
	// revision even for an automation-only edit. Its consumer must receive
	// the committed snapshot, with all retained inventory values intact.
	committed, err := s.replenish.ExportPolicy("cpa")
	if err != nil {
		t.Fatal("committed inventory policy unavailable", err)
	}
	expectedPolicy.Revision = committed.Revision
	if committed != expectedPolicy || committed.Revision != policy.Revision+1 {
		t.Fatal("automation-only save changed independent inventory fields")
	}
	if result.err != nil || result.policy != expectedPolicy {
		t.Fatal("unrelated save changed or invalidated the inventory policy", result.err)
	}
	after, err := s.replenish.AutomaticTarget()
	if err != nil || after != selected {
		t.Fatal("account-only edit changed the manual execute target fence", after, err)
	}
}
