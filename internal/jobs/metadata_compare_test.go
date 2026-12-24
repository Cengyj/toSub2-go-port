package jobs

import (
	"reflect"
	"testing"
	"time"

	"tosub2-go-port/internal/resetlog"
)

// Compare projected bytes from a cold build and a warm build after in-place
// edits. No store, recovery, cleanup or other command is run twice.
func TestMetadataProjectionWarmRowsMatchColdEncoding(t *testing.T) {
	now := time.Unix(1789100000, 123).UTC()
	j := &Job{ID: "source-compare", Email: "source@example.test", CreatedAt: now,
		Logs: []string{"one", "two"}, LogEntries: []LogEntry{{At: now, Message: "one"}, {At: now, Message: "two"}},
		StartedAt: &now, LastAuthRequirements: map[string]bool{"synthetic": false}}
	var cache metadataProjectionCache
	check := func(edit string) {
		t.Helper()
		warm := cache.begin(1)
		got, err := warm.encodedJob(j)
		cold := metadataProjectionCache{}.begin(1)
		want, coldErr := cold.encodedJob(j)
		if err != nil || coldErr != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("warm projection disagreed with a rebuild after %s", edit)
		}
		warm.previous = nil
		cache = warm
	}
	check("first build")
	check("unchanged")
	j.LogEntries[1].Message = "changed"
	check("nested edit")
	j.Logs[0] = "changed"
	check("same-length replacement")
	j.LogEntries[0].Diagnostic = &resetlog.Detail{Seq: 1}
	check("legacy diagnostic")
	j.LogEntries[0].Diagnostic.Seq++
	check("mutated diagnostic")
	j.LogEntries[0].Diagnostic = nil
	j.LastAuthRequirements["synthetic"] = true
	check("map edit")
	*j.StartedAt = now.Add(time.Minute)
	check("pointer edit")
	j.LogEntries, j.Logs = []LogEntry{}, []string{}
	check("empty logs")
	j.LogEntries, j.Logs = nil, nil
	check("nil logs")
	j.LogEntries, j.Logs = []LogEntry{}, []string{}
	check("empty after nil")
	j.Automation = AutomationRef{CycleID: "cycle", ChildID: "child", Purpose: AutomaticPurposeRepair401, PolicyRevision: 1, Target: UploadTargetCPA, ConfigRevision: "connection"}
	check("automatic provenance")
	for _, edit := range []struct {
		name  string
		apply func(*AutomationRef)
	}{
		{"cycle", func(ref *AutomationRef) { ref.CycleID = "replacement-cycle" }},
		{"child", func(ref *AutomationRef) { ref.ChildID = "replacement-child" }},
		{"purpose", func(ref *AutomationRef) { ref.Purpose = AutomaticPurposeReplenishAccount }},
		{"policy revision", func(ref *AutomationRef) { ref.PolicyRevision++ }},
		{"target", func(ref *AutomationRef) { ref.Target = UploadTargetSub2API }},
		{"connection revision", func(ref *AutomationRef) { ref.ConfigRevision = "replacement-connection" }},
	} {
		edit.apply(&j.Automation)
		check("automatic " + edit.name)
	}
	j.AutomationResultSaved = true
	check("current automatic grant saved")
	j.Automation, j.AutomationResultSaved = AutomationRef{}, false
	check("manual operation clears automatic provenance")
}

func TestMetadataProjectionComparisonMatchesDeepEqual(t *testing.T) {
	at := time.Unix(1777777777, 1).UTC()
	diagnostic := &resetlog.Detail{Seq: 1}
	source := Job{ID: "fixture", Logs: []string{"same", "line"}, LogEntries: []LogEntry{{At: at, Message: "same"}, {At: at, Message: "line", Diagnostic: diagnostic}}}
	cache := metadataProjectionCache{}.begin(1)
	compare := func(a, b *Job) {
		t.Helper()
		if cache.sameSource(a, *b) != reflect.DeepEqual(a, b) {
			t.Fatal("typed log comparison changed complete source equality")
		}
		if !reflect.DeepEqual(cache.compare, &Job{}) {
			t.Fatal("comparison retained the candidate")
		}
	}
	compare(nil, &source)
	compare(&source, &source)
	copyJob := cloneJob(&source)
	copiedDiagnostic := *diagnostic
	copyJob.LogEntries[1].Diagnostic = &copiedDiagnostic
	compare(&source, copyJob)
	copiedDiagnostic.Seq++
	compare(&source, copyJob)
	copyJob.LogEntries[1].Diagnostic = diagnostic
	// Every settable field in the actual Job type is changed independently.
	// A future field must still participate without another production list.
	v := reflect.ValueOf(copyJob).Elem()
	checked := 0
	for i := range v.NumField() {
		field := v.Field(i)
		if !field.CanSet() {
			continue
		}
		prev := reflect.New(field.Type()).Elem()
		prev.Set(field)
		switch field.Kind() {
		case reflect.Bool:
			field.SetBool(!field.Bool())
		case reflect.Int:
			field.SetInt(field.Int() + 1)
		case reflect.String:
			field.SetString(field.String() + "changed")
		case reflect.Pointer:
			field.Set(reflect.New(field.Type().Elem()))
		case reflect.Map:
			field.Set(reflect.MakeMap(field.Type()))
		case reflect.Slice:
			if field.IsNil() {
				field.Set(reflect.MakeSlice(field.Type(), 0, 0))
			} else {
				field.SetZero()
			}
		case reflect.Struct:
			switch field.Type() {
			case reflect.TypeOf(at):
				field.Set(reflect.ValueOf(at))
			case reflect.TypeOf(AutomationRef{}):
				field.Set(reflect.ValueOf(AutomationRef{CycleID: "cycle", ChildID: "child", Purpose: AutomaticPurposeRepair401, PolicyRevision: 1, Target: UploadTargetCPA, ConfigRevision: "connection"}))
			default:
				t.Fatal("cover new struct field", v.Type().Field(i).Name)
			}
		default:
			t.Fatal("cover new field type", field.Type())
		}
		if cache.sameSource(&source, *copyJob) || reflect.DeepEqual(&source, copyJob) {
			t.Fatal("source edit omitted", v.Type().Field(i).Name)
		}
		if !reflect.DeepEqual(cache.compare, &Job{}) {
			t.Fatal("changed row retained in temporary comparison state")
		}
		field.Set(prev)
		checked++
	}
	if checked == 0 {
		t.Fatal("did not compare fields")
	}
	t.Logf("source fields checked=%d", checked)
	// Automation identity must remain complete when only one nested member
	// changes. A new member is intentionally a test failure until covered.
	base := source
	base.Automation = AutomationRef{CycleID: "cycle", ChildID: "child", Purpose: AutomaticPurposeRepair401, PolicyRevision: 1, Target: UploadTargetCPA, ConfigRevision: "connection"}
	for i := range reflect.TypeOf(base.Automation).NumField() {
		changed := base
		field := reflect.ValueOf(&changed.Automation).Elem().Field(i)
		switch field.Kind() {
		case reflect.String:
			field.SetString(field.String() + "changed")
		case reflect.Int64:
			field.SetInt(field.Int() + 1)
		default:
			t.Fatal("cover new automation member", reflect.TypeOf(base.Automation).Field(i).Name)
		}
		compare(&base, &changed)
	}
	changed := base
	changed.automaticReceiptFinal = true
	compare(&base, &changed)
	compare(&Job{}, &Job{Logs: []string{}})
	compare(&Job{}, &Job{LogEntries: []LogEntry{}})
	compare(&Job{Logs: []string{"a"}}, &Job{Logs: []string{"b"}})
	compare(&Job{LogEntries: []LogEntry{{Message: "a"}}}, &Job{LogEntries: []LogEntry{{Message: "b"}}})
}
