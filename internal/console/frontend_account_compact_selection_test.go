package console

import (
	"context"
	"embed"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
)

// Browser fixtures serve the same compact fields as the console, including
// false capabilities and zero attempts. Only the visible rows own log reads.
func browserCompletedAccount(id, email string) accountSelection {
	created := time.Date(2026, time.December, 18, 10, 0, 0, 123456789, time.UTC)
	return accountSelection{
		ID: id, Email: email, AccountVersion: "seen-" + id,
		CreatedAt: created, LastOperationAt: created.Add(24 * time.Hour), AuthorizationMethod: "chatgpt", LoginMode: "email_otp",
		Status: "completed", OperationStatus: "succeeded", CanDownload: true,
	}
}

func browserCompletedAccountPage(selection []accountSelection) map[string]any {
	type visibleRow struct {
		accountSelection
		AccountRecordVersion string `json:"accountRecordVersion"`
	}
	rows := make([]visibleRow, len(selection))
	for i, account := range selection {
		rows[i] = visibleRow{account, "record-" + account.ID}
	}
	return map[string]any{
		"jobs": rows, "selection": selection, "selectionMode": "compact",
		"pagination":   map[string]int{"page": 1, "pageSize": 20, "total": len(rows), "totalAll": len(rows), "totalPages": 1},
		"stats":        map[string]int{"active": 0, "queued": 0, "completed": len(rows), "available": len(rows)},
		"cancellation": map[string]any{"count": 0, "version": "empty"},
	}
}

const compactAccountSelectionFixture = `
const compactStrings=["id","email","accountVersion","loginMode","createdAt","lastOperationAt","authorizationMethod","status","operationStatus","totpWorkflowStatus"];
const compactBooleans=["canResume","canDownload","canRegenerate","canRetry","canForceRelogin","canSetupTotp","canResetTotp","canAddPassword","canCompleteTotp","totpExportBlocked","totpRecoveryPending","totpCredentialInvalidated","totpCompletionPending"];
function compactRow(id="saved"){return {id,email:id+"@example.invalid",accountVersion:"account-"+id,loginMode:"email_otp",createdAt:"0001-01-01T00:00:00Z",lastOperationAt:"2026-11-24T00:00:00.123456789Z",attempt:0,authorizationMethod:"chatgpt",status:"completed",operationStatus:"succeeded",totpWorkflowStatus:"",...Object.fromEntries(compactBooleans.map(key=>[key,false]))};}
function visibleAccount(row){return {...row,accountRecordVersion:"record-"+row.id,prompt:"visible row detail"};}
function compactSnapshot(rows=[compactRow()]){return {selectionMode:"compact",jobs:rows.map(visibleAccount),selection:rows,pagination:{page:1,pageSize:20,total:rows.length,totalPages:1,totalAll:rows.length},stats:{active:0,queued:0,completed:rows.length,available:0},cancellation:{version:"empty",count:0}};}
`

func TestFrontendAccountPollingRequestsCompactSelectionForBothReadRoutes(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountPollingScopeFixture)
	frontendPollingRun(t, vm, `
assert(requests[0].url==="/api/jobs?selection=compact&page=1"&&!requests[0].options.method,"ordinary polling did not opt into the compatible compact response");
props={...props,page:2,emailFilter:["one@example.invalid","two@example.invalid"]};renderAccounts();
`)
	frontendPollingRun(t, vm, `
assert(requests.length===2&&requests[1].url==="/api/jobs/query?selection=compact"&&requests[1].options.method==="POST","filtered read did not request compact selection");
const body=JSON.parse(requests[1].options.body);assert(Object.keys(body).sort().join()==="emails,page"&&body.page===2&&body.emails.join()===props.emailFilter.join(),"compact negotiation changed the existing filter body contract");
unmount();assert(timers.size===0,"compact read negotiation leaked request timers");
`)
}

func TestFrontendAccountPollingReadsBrowserFixtureScope(t *testing.T) {
	page := browserCompletedAccountPage([]accountSelection{browserCompletedAccount("selected", "selected@example.invalid")})
	page["cancellation"] = map[string]any{"count": 1, "version": "hidden-queue"}
	fixtures, err := json.Marshal([]map[string]any{page, browserCompletedAccountPage([]accountSelection{})})
	if err != nil {
		t.Fatal(err)
	}
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	if err := vm.Set("browserFixtures", string(fixtures)); err != nil {
		t.Fatal(err)
	}
	frontendPollingRun(t, vm, accountPollingScopeFixture)
	frontendPollingRun(t, vm, `const [populated,empty]=JSON.parse(browserFixtures);ok(requests[0],populated);`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&presented.jobs[0].accountRecordVersion==="record-selected"&&presented.selection[0].accountVersion==="seen-selected","browser fixture lost account identity");
assert(presented.stats.cancellation.version==="hidden-queue"&&presented.stats.queued===0,"hidden cancellation scope was replaced by page totals");
refresh();`)
	frontendPollingRun(t, vm, `ok(requests[1],empty);`)
	frontendPollingRun(t, vm, `assert(presented.connected&&!presented.jobs.length&&presented.stats.cancellation.version==="empty","empty fixture retained earlier rows");unmount();`)
}

func TestFrontendAccountPollingValidatesEveryCompactSelectionFieldBeforePublishing(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountPollingScopeFixture)
	frontendPollingRun(t, vm, `ok(requests[0],compactSnapshot());`)
	frontendPollingRun(t, vm, `
var kept={jobs:presented.jobs,selection:presented.selection,pagination:presented.pagination,stats:presented.stats},invalidSnapshots=[];
for(const key of [...compactStrings,"attempt",...compactBooleans]){
 const missing=compactRow("obsolete");delete missing[key];invalidSnapshots.push(compactSnapshot([missing]));
 invalidSnapshots.push(compactSnapshot([{...compactRow("obsolete"),[key]:null}]));
 invalidSnapshots.push(compactSnapshot([{...compactRow("obsolete"),[key]:compactBooleans.includes(key)?"false":key==="attempt"?"0":false}]));
}
for(const patch of [{accountVersion:""},{accountVersion:" "},{accountVersion:" x"},{accountVersion:"x".repeat(257)},{attempt:-1},{attempt:0.5},{attempt:9007199254740992},{id:""},{status:""},{authorizationMethod:"unrecognized"},{createdAt:""},{createdAt:"not-a-date"},{lastOperationAt:"2026-11-24"}])invalidSnapshots.push(compactSnapshot([{...compactRow("obsolete"),...patch}]));
invalidSnapshots.push({...compactSnapshot(),selectionMode:undefined},{...compactSnapshot(),selectionMode:null},{...compactSnapshot(),selectionMode:"future-mode"},{...compactSnapshot(),selection:undefined},{...compactSnapshot(),selection:null});
invalidSnapshots.push(compactSnapshot([compactRow("duplicate"),compactRow("duplicate")]));
var invalidCount=invalidSnapshots.length;
`)
	count := vm.Get("invalidCount").ToInteger()
	for index := int64(0); index < count; index++ {
		if err := vm.Set("invalidIndex", index); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, `var publishedBefore=published;refresh();`)
		frontendPollingRun(t, vm, `ok(requests.at(-1),invalidSnapshots[invalidIndex]);`)
		frontendPollingRun(t, vm, `
assert(published===publishedBefore,"invalid compact response published part of the snapshot at index "+invalidIndex);
for(const key of Object.keys(kept))assert(presented[key]===kept[key],"invalid compact response replaced "+key+" at index "+invalidIndex);
assert(!presented.connected&&presented.error==="账号列表响应不完整","invalid compact response was not reported safely");
`)
	}
	frontendPollingRun(t, vm, `refresh();`)
	frontendPollingRun(t, vm, `
const compatible={...compactRow("empty-email"),email:"",operationStatus:"",lastOperationAt:"0001-01-01T00:00:00Z",future:{enabled:false,weight:0,models:[]}};
ok(requests.at(-1),compactSnapshot([compatible]));
`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&!presented.error&&presented.selection[0].email===""&&presented.selection[0].lastOperationAt==="0001-01-01T00:00:00Z","compact recovery rejected empty email or zero Go timestamps");
for(const key of compactBooleans)assert(presented.selection[0][key]===false,"explicit false capability was defaulted or lost");
assert(presented.selection[0].attempt===0&&presented.selection[0].future.models.length===0&&presented.selection[0].future.enabled===false,"compact validation stripped explicit zero or unknown fields");
refresh();
`)
	frontendPollingRun(t, vm, `const legacy={jobs:[{id:"legacy",email:""}],stats:{active:0,queued:0,completed:0}};ok(requests.at(-1),legacy);`)
	frontendPollingRun(t, vm, `
assert(!presented.connected&&presented.jobs[0].id==="empty-email"&&presented.selection[0].id==="empty-email","unmarked response replaced a verified compact page");
refresh();
`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),compactSnapshot([]));`)
	frontendPollingRun(t, vm, `assert(presented.connected&&presented.jobs.length===0&&presented.selection.length===0,"valid empty compact snapshot failed");unmount();assert(timers.size===0,"compact validation leaked timers");`)
}

func TestFrontendAccountPollingAcceptsActualCompactHTTPProjection(t *testing.T) {
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	root, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vault := credentials.NewMemoryStore()
	manager := jobs.NewManager(context.Background(), 1, root, nil)
	manager.SetCredentialStore(vault)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := manager.Shutdown(ctx); err != nil {
			t.Error("synthetic compact manager did not shut down:", err)
		}
	})
	if _, err := manager.Submit(jobs.Spec{ID: "compact-empty-email", ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	server := NewServer(config.Config{OutputRoot: root.Root, StartupToken: "synthetic"}, manager, embed.FS{}, nil, vault)
	t.Cleanup(server.Close)
	response := frontendRequest(server, http.MethodGet, "/api/jobs?selection=compact&page=1", nil, "synthetic")
	if response.Code != http.StatusOK {
		t.Fatalf("compact list returned HTTP %d", response.Code)
	}
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	if err := vm.Set("actualSnapshot", response.Body.String()); err != nil {
		t.Fatal(err)
	}
	frontendPollingRun(t, vm, accountPollingScopeFixture)
	frontendPollingRun(t, vm, `const data=JSON.parse(actualSnapshot);assert(data.selectionMode==="compact"&&Object.keys(data.selection[0]).length===24,"server did not produce the reviewed compact contract");ok(requests[0],data);`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&!presented.error&&presented.jobs[0].id==="compact-empty-email"&&presented.selection[0].email==="","actual compact HTTP projection was rejected or changed identity");
assert(presented.selection[0].canCompleteTotp===false&&typeof presented.selection[0].lastOperationAt==="string","actual compact index omitted a command generation or explicit safety capability");
assert(presented.selection[0].loginMode===presented.jobs[0].loginMode,"actual compact index lost the public login mode used for authorization choices");
assert(presented.selection[0].accountVersion&&presented.selection[0].accountVersion===presented.jobs[0].accountVersion,"actual compact index did not bind observations to the current row");
unmount();
`)
}

func TestFrontendAccountPollingRejectsInconsistentCompactPage(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountPollingScopeFixture)
	frontendPollingRun(t, vm, `
var rows=[compactRow("first"),compactRow("second"),compactRow("third")];
var complete={...compactSnapshot(rows),jobs:rows.slice(0,2).map(visibleAccount),pagination:{page:1,pageSize:2,total:3,totalPages:2,totalAll:9}};
ok(requests[0],complete);
`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&presented.selection.length===3&&presented.jobs.length===2,"valid cross-page compact snapshot was rejected");
var retained={jobs:presented.jobs,selection:presented.selection,pagination:presented.pagination,stats:presented.stats};
var inconsistent=[
 {...complete,selection:rows.slice(0,2)},
 {...complete,jobs:complete.jobs.slice(0,1)},
 {...complete,jobs:rows},
 {...complete,jobs:[visibleAccount(compactRow("outside")),complete.jobs[1]]},
 {...complete,jobs:[complete.jobs[1],complete.jobs[0]]},
 {...complete,jobs:[visibleAccount(rows[2]),complete.jobs[1]]},
 {...complete,jobs:[{...complete.jobs[0],accountVersion:"new"},complete.jobs[1]]},
 ...[undefined,null," "," x","x".repeat(257)].map(accountRecordVersion=>({...complete,jobs:[{...complete.jobs[0],accountRecordVersion},complete.jobs[1]]})),
 {...complete,selection:[rows[0],rows[1],{...rows[2],accountVersion:null}]},
 {...complete,selection:[rows[0],rows[1],{...rows[2],accountVersion:undefined}]},
 {...complete,pagination:undefined},
 {...complete,stats:{...complete.stats,available:undefined}},
 ...[{page:3},{totalPages:1},{totalPages:3},{total:2},{totalAll:2},{totalAll:undefined},{page:2}].map(patch=>({...complete,pagination:{...complete.pagination,...patch}})),
 ...[...compactStrings,"attempt",...compactBooleans].map(key=>({...complete,jobs:complete.jobs.map((row,index)=>index?row:{...row,[key]:compactBooleans.includes(key)?!row[key]:key==="attempt"?row[key]+1:row[key]+"-different"})})),
];
var inconsistentCount=inconsistent.length;
`)
	for index := int64(0); index < vm.Get("inconsistentCount").ToInteger(); index++ {
		if err := vm.Set("inconsistentIndex", index); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, `var before=published;refresh();`)
		frontendPollingRun(t, vm, `ok(requests.at(-1),inconsistent[inconsistentIndex]);`)
		frontendPollingRun(t, vm, `
assert(published===before&&!presented.connected&&presented.error==="账号列表响应不完整","inconsistent compact page was published at index "+inconsistentIndex);
for(const key of Object.keys(retained))assert(presented[key]===retained[key],"inconsistent response replaced retained "+key);
`)
	}
	frontendPollingRun(t, vm, `refresh();`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),{...complete,jobs:[visibleAccount(rows[2])],pagination:{...complete.pagination,page:2}});`)
	frontendPollingRun(t, vm, `assert(presented.connected&&presented.jobs[0].id==="third"&&presented.selection.length===3&&presented.page===2,"valid final compact page or server page correction was rejected");unmount();assert(timers.size===0,"compact page consistency validation leaked timers");`)
}

func TestFrontendCompactSelectionPreservesCrossPageActions(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountCollection.js")
	frontendPollingRun(t, vm, compactAccountSelectionFixture+`
function renderCollection(){hookCursor=0;const result=Insights.useAccountCollection();for(const run of effectQueue.splice(0))run();return result;}
var collection=renderCollection(),one={...compactRow("one"),canDownload:true,canForceRelogin:true},two={...compactRow("two"),canDownload:true,canResetTotp:true};
collection.setJobs([one]);collection.setJobSelectionIndex([one,two]);collection.setSelectedJobIds(new Set(["one","two"]));collection=renderCollection();
assert(collection.selectedJobs.length===2&&collection.canUploadSelected&&collection.forceReloginSelectedCount===1&&collection.totpResetSelectedCount===1,"compact index lost cross-page command eligibility");
collection.setPage(2);collection.setJobs([two]);collection=renderCollection();
assert(collection.selectedJobIds.size===2&&collection.selectedJobs.length===2&&collection.allPageSelected,"page change discarded the off-page selection");
collection.toggleAllOnPage();collection=renderCollection();assert(collection.selectedJobIds.size===1&&collection.selectedJobIds.has("one"),"page-only toggle changed the off-page selection");
collection.setJobSelectionIndex([{...one,totpCompletionPending:true,totpExportBlocked:true,canDownload:false},two]);collection=renderCollection();
assert(!collection.canUploadSelected&&!collection.canDownloadSelected,"compact security update retained old bulk capabilities");
collection.setJobSelectionIndex([two]);renderCollection();collection=renderCollection();assert(collection.selectedJobIds.size===0,"removed account survived selection revalidation");unmount();
`)
}
