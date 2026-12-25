package console

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"

	"tosub2-go-port/internal/jobs"
)

// Directory fixtures deliberately reuse an ID and email across the two
// domains. A typed wrapper, rather than either raw value, owns row identity.
const accountDirectoryFixture = compactAccountSelectionFixture + `
var URLSearchParams=class {
 constructor(value){this.values=Object.entries(value);}
 toString(){return this.values.map(([key,value])=>encodeURIComponent(key)+"="+encodeURIComponent(value)).join("&");}
};
function cloneDirectory(value){return JSON.parse(JSON.stringify(value));}
function directoryAccount(id="a".repeat(64),patch={}){return {type:"account",id:"account:"+id,account:{...compactRow(id),accountRecordVersion:"record-"+id,email:"shared@example.invalid",...patch}};}
function directoryCredential(id="a".repeat(64),patch={}){return {type:"credential",id:"credential:"+id,credential:{id,email:"shared@example.invalid",userId:"user-one",workspace:"workspace-one",revision:1,generation:1,state:"available",authorizationMethod:"chatgpt",authorizationRevision:"1".repeat(64),canQuery:true,canCheck:true,canRefreshSubscription:true,canEditExpiration:true,actions:{upload:true,repeatUpload:false,download:true,remove:true,activate:true},compatible:["sub2api","cpa"],scopedReferences:false,useTargetSettings:false,importedAt:"2026-11-24T00:00:00Z",...patch}};}
function directorySnapshot(rows=[directoryAccount(),directoryCredential()],options={}){
 const type=options.type||"all",page=options.page||1,pageSize=options.pageSize||20;
 const accounts=type==="credentials"?null:rows.filter(row=>row.type==="account").length;
 const credentials=type==="accounts"?null:rows.filter(row=>row.type==="credential").length;
 const counts=options.counts||{accounts,credentials,total:rows.length};
 const credentialCounts=type==="accounts"?null:options.credentialCounts||rows.reduce((counts,row)=>{if(row.type==="credential")counts[row.credential.state]=(counts[row.credential.state]||0)+1;return counts;},{});
 const sources={accounts:{included:type!=="credentials",available:type==="credentials"?null:true},credentials:{included:type!=="accounts",available:type==="accounts"?null:true}};
 return {type,selectionMode:"typed",items:cloneDirectory(rows.slice((page-1)*pageSize,page*pageSize)),selection:rows,total:rows.length,counts,sources,credentialCounts,
   pagination:{page,pageSize,total:rows.length,totalPages:Math.max(1,Math.ceil(rows.length/pageSize)),totalAll:counts.total},
   stats:{active:0,queued:0,completed:accounts||0,available:0},...(type==="credentials"?{}:{cancellation:{count:0,version:"empty"}}),filter:{active:false,requested:0,matched:rows.length}};
}
function directorySummary(type="all",accounts=2,credentials=3){return {
 type,total:(type==="credentials"?0:accounts)+(type==="accounts"?0:credentials),
 counts:{accounts:type==="credentials"?null:accounts,credentials:type==="accounts"?null:credentials,total:(type==="credentials"?0:accounts)+(type==="accounts"?0:credentials)},
 sources:{accounts:{included:type!=="credentials",available:type==="credentials"?null:true},credentials:{included:type!=="accounts",available:type==="accounts"?null:true}}
};}
`

const accountDirectoryPollingSetup = `
var presented={},published=0;
function publish(key){return value=>{presented[key]=value;published++;};}
var props={token:"session-A",page:1,emailFilter:[],directory:true,directoryFilter:{type:"all"},
 setJobs:publish("jobs"),setJobSelectionIndex:publish("selection"),setDirectory:publish("directory"),setTotal:publish("total"),
 setPagination:publish("pagination"),setStats:publish("stats"),setPage:publish("page"),
 setConnected:value=>{presented.connected=value;},setConnectionError:value=>{presented.error=value;}};
function renderDirectory(commit=true){hookCursor=0;const value=Insights.useAccountPolling(props);if(commit)for(const run of effectQueue.splice(0))run();return value;}
`

const accountDirectoryPollingFixture = accountDirectoryFixture + accountDirectoryPollingSetup + `var refresh=renderDirectory();`

func TestFrontendAccountDirectorySeparatesTypedIdentityAndCapabilities(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryFixture+`
var sameId="a".repeat(64),account=directoryAccount(sameId,{canDownload:true}),credential=directoryCredential(sameId,{canDownload:true,canForceRelogin:true,canResetTotp:true});
var validated=Insights.validateAccountDirectory(directorySnapshot([account,credential]));
assert(validated.items.length===2&&validated.selection.length===2,"same raw identity was merged across types");
assert(validated.items[0].id!==validated.items[1].id&&validated.items[0].account.email===validated.items[1].credential.email,"fixture did not retain both typed identities and the shared email");
assert(validated.jobs.length===1&&validated.accountSelection.length===1&&validated.accountSelection[0]===account.account,"credential entered account capability projection");
assert(validated.credentials.length===1&&validated.credentialSelection[0]===credential.credential,"credential projection was lost or converted into an account");
assert(validated.accountSelection[0].id===sameId&&!validated.accountSelection[0].id.includes(":"),"account command index received a typed wrapper ID");
for(const type of ["accounts","credentials"]){
 const rows=type==="accounts"?[account]:[credential],current=Insights.validateAccountDirectory(directorySnapshot(rows,{type}));
 const omitted=type==="accounts"?"credentials":"accounts";
 assert(current.counts[omitted]===null&&current.sources[omitted].available===null&&!current.sources[omitted].included,"omitted source was falsely reported empty or healthy");
 assert(type!=="credentials"||(!current.jobs.length&&!current.accountSelection.length&&current.cancellation===undefined),"pure credential list granted account command inputs");
}
`)
	for _, email := range []string{"", "same@example.invalid"} {
		t.Run("account_email_"+email, func(t *testing.T) {
			if err := vm.Set("acceptedAccountEmail", email); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `var accepted=Insights.validateAccountDirectory(directorySnapshot([directoryAccount("empty-email",{email:acceptedAccountEmail})],{type:"accounts"}));assert(accepted.jobs[0].email===acceptedAccountEmail,"directory changed a legacy account email");`)
		})
	}
}

func TestFrontendAccountDirectoryKeepsUnsupportedGrantIsolated(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryFixture+`
const supported=directoryAccount("supported",{canDownload:true}),old=directoryAccount("legacy",{authorizationMethod:"unsupported",canForceRelogin:true});
const data=Insights.validateAccountDirectory(directorySnapshot([supported,old,directoryCredential()]));
assert(data.jobs.length===2&&data.accountSelection.length===2&&data.credentials.length===1,"one old authorization made unrelated rows unreadable");
for(const rows of [data.jobs,data.accountSelection]){
 assert(rows[0].authorizationMethod==="chatgpt"&&rows[0].canDownload,"a supported account lost its saved grant");
 assert(rows[1].authorizationMethod==="unsupported"&&rows[1].canForceRelogin&&!rows[1].canDownload,"a legacy grant was replaced with default authorization or lost its recovery action");
}
`)
}

func TestFrontendAccountDirectoryRejectsMalformedTypedSnapshots(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryFixture+`var baseline=directorySnapshot();Insights.validateAccountDirectory(baseline);`)
	cases := []struct{ name, mutation string }{
		{"unknown_type", `invalid.selection[1].type="future";invalid.items[1].type="future";`},
		{"missing_wrapper_type", `delete invalid.selection[1].type;delete invalid.items[1].type;`},
		{"credential_with_account_payload", `invalid.selection[1].account=invalid.selection[0].account;invalid.items[1].account=invalid.items[0].account;`},
		{"missing_selection_mode", `delete invalid.selectionMode;`},
		{"missing_account_version", `delete invalid.selection[0].account.accountVersion;delete invalid.items[0].account.accountVersion;`},
		{"missing_record_version", `delete invalid.items[0].account.accountRecordVersion;`},
		{"blank_record_version", `invalid.items[0].account.accountRecordVersion=" ";`},
		{"missing_login_mode", `delete invalid.selection[0].account.loginMode;delete invalid.items[0].account.loginMode;`},
		{"account_version_mismatch", `invalid.selection[0].account.accountVersion="old";invalid.items[0].account.accountVersion="new";`},
		{"account_version_null", `invalid.selection[0].account.accountVersion=null;invalid.items[0].account.accountVersion=null;`},
		{"account_version_empty", `invalid.selection[0].account.accountVersion=" ";invalid.items[0].account.accountVersion=" ";`},
		{"account_with_credential_payload", `invalid.selection[0].credential=invalid.selection[1].credential;invalid.items[0].credential=invalid.items[1].credential;`},
		{"unprefixed_identity", `invalid.selection[1].id=invalid.selection[1].credential.id;invalid.items[1].id=invalid.items[1].credential.id;`},
		{"wrong_prefix", `invalid.selection[1].id="account:"+invalid.selection[1].credential.id;invalid.items[1].id=invalid.selection[1].id;`},
		{"different_payload_identity", `invalid.selection[1].credential.id="b".repeat(64);invalid.items[1].credential.id="b".repeat(64);`},
		{"duplicate_typed_identity", `invalid.selection[1]=cloneDirectory(invalid.selection[0]);invalid.items[1]=cloneDirectory(invalid.items[0]);`},
		{"unsupported_response_type", `invalid.type="future";`},
		{"missing_response_type", `delete invalid.type;`},
		{"source_not_in_requested_type", `invalid.type="accounts";`},
		{"included_source_unavailable", `invalid.sources.credentials.available=false;`},
		{"omitted_source_with_rows", `invalid.sources.credentials={included:false,available:null};invalid.counts.credentials=null;invalid.counts.total=1;invalid.pagination.totalAll=1;`},
		{"omitted_source_reported_empty", `invalid=directorySnapshot([directoryAccount()],{type:"accounts"});invalid.counts.credentials=0;`},
		{"omitted_source_reported_healthy", `invalid=directorySnapshot([directoryAccount()],{type:"accounts"});invalid.sources.credentials.available=true;`},
		{"source_count_too_small", `invalid.counts.accounts=0;invalid.counts.credentials=2;invalid.credentialCounts.available=2;`},
		{"missing_credential_counts", `delete invalid.credentialCounts;`},
		{"null_credential_counts", `invalid.credentialCounts=null;`},
		{"credential_count_wrong_state", `invalid.credentialCounts={paused:1};`},
		{"credential_count_unknown_state", `invalid.credentialCounts={future:1};`},
		{"credential_count_missing_state", `invalid.credentialCounts={};`},
		{"credential_count_too_large", `invalid.credentialCounts.available=2;`},
		{"credential_count_negative", `invalid.credentialCounts.available=-1;`},
		{"credential_count_fractional", `invalid.credentialCounts.available=0.5;`},
		{"credential_count_string", `invalid.credentialCounts.available="1";`},
		{"credential_count_when_omitted", `invalid=directorySnapshot([directoryAccount()],{type:"accounts"});invalid.credentialCounts={};`},
		{"filtered_total_disagrees", `invalid.total=1;`},
		{"total_all_disagrees", `invalid.pagination.totalAll=3;`},
		{"count_sum_disagrees", `invalid.counts.accounts=0;`},
		{"reversed_page", `invalid.items.reverse();`},
		{"missing_page_item", `invalid.items.pop();`},
		{"missing_selection_item", `invalid.selection.pop();`},
		{"missing_pagination", `delete invalid.pagination;`},
		{"out_of_range_page", `invalid.pagination.page=2;`},
		{"wrong_page_count", `invalid.pagination.totalPages=2;`},
		{"missing_account_status", `invalid.selection[0].account.status="";invalid.items[0].account.status="";`},
		{"typed_identity_in_account_id", `invalid=directorySnapshot([directoryAccount("credential:"+"a".repeat(64))],{type:"accounts"});`},
		{"account_identity_traversal", `invalid=directorySnapshot([directoryAccount("../another")],{type:"accounts"});`},
		{"account_identity_query", `invalid=directorySnapshot([directoryAccount("one?second")],{type:"accounts"});`},
		{"account_identity_dot", `invalid=directorySnapshot([directoryAccount("..")],{type:"accounts"});`},
		{"invalid_account_capability", `invalid.selection[0].account.canDownload="true";invalid.items[0].account.canDownload="true";`},
		{"changed_account_capability", `invalid.items[0].account.canDownload=true;`},
		{"changed_account_generation", `invalid.items[0].account.attempt++;`},
		{"invalid_credential_identity", `invalid.selection[1].credential.id="not-an-inventory-id";invalid.items[1].credential.id="not-an-inventory-id";invalid.selection[1].id=invalid.items[1].id="credential:not-an-inventory-id";`},
		{"missing_credential_revision", `delete invalid.selection[1].credential.revision;delete invalid.items[1].credential.revision;`},
		{"zero_credential_revision", `invalid.selection[1].credential.revision=0;invalid.items[1].credential.revision=0;`},
		{"fractional_credential_generation", `invalid.selection[1].credential.generation=1.5;invalid.items[1].credential.generation=1.5;`},
		{"unsafe_credential_generation", `invalid.selection[1].credential.generation=9007199254740992;invalid.items[1].credential.generation=9007199254740992;`},
		{"unknown_credential_state", `invalid.selection[1].credential.state="future";invalid.items[1].credential.state="future";`},
		{"invalid_credential_time", `invalid.selection[1].credential.importedAt="2026-11-24";invalid.items[1].credential.importedAt="2026-11-24";`},
		{"missing_credential_action", `delete invalid.selection[1].credential.actions.upload;delete invalid.items[1].credential.actions.upload;`},
		{"invalid_credential_action", `invalid.selection[1].credential.actions.remove="false";invalid.items[1].credential.actions.remove="false";`},
		{"invalid_optional_credential_action", `invalid.selection[1].credential.actions.currentUnconfirmed="false";invalid.items[1].credential.actions.currentUnconfirmed="false";`},
		{"invalid_credential_compatibility", `invalid.selection[1].credential.compatible=["future"];invalid.items[1].credential.compatible=["future"];`},
		{"invalid_credential_scope", `invalid.selection[1].credential.scopedReferences="false";invalid.items[1].credential.scopedReferences="false";`},
		{"changed_credential_revision", `invalid.items[1].credential.revision++;`},
		{"changed_credential_generation", `invalid.items[1].credential.generation++;`},
		{"changed_credential_state", `invalid.items[1].credential.state="paused";`},
		{"changed_credential_action", `invalid.items[1].credential.actions.upload=false;`},
		{"changed_credential_warning", `invalid.items[1].credential.actions.currentUnconfirmed=true;`},
		{"changed_credential_recovery", `invalid.items[1].credential.actions.recover=true;`},
		{"changed_credential_removal_reason", `invalid.items[1].credential.actions.removeReason="local_removed";`},
		{"changed_credential_user", `invalid.items[1].credential.userId="another-user";`},
		{"changed_credential_workspace", `invalid.items[1].credential.workspace="another-workspace";`},
		{"changed_credential_compatibility", `invalid.items[1].credential.compatible=["cpa"];`},
		{"changed_credential_scope", `invalid.items[1].credential.scopedReferences=true;`},
		{"invalid_credential_observation_capability", `invalid.selection[1].credential.canQuery="true";invalid.items[1].credential.canQuery="true";`},
		{"missing_credential_observation_authorization", `delete invalid.selection[1].credential.authorizationRevision;delete invalid.items[1].credential.authorizationRevision;`},
		{"malformed_credential_observation_authorization", `invalid.selection[1].credential.authorizationRevision="x".repeat(64);invalid.items[1].credential.authorizationRevision="x".repeat(64);`},
		{"empty_credential_observation_authorization", `invalid.selection[1].credential.authorizationRevision=" ";invalid.items[1].credential.authorizationRevision=" ";`},
		{"wrong_credential_observation_method", `invalid.selection[1].credential.authorizationMethod="unsupported";invalid.items[1].credential.authorizationMethod="unsupported";`},
		{"changed_credential_observation_authorization", `invalid.items[1].credential.authorizationRevision="2".repeat(64);`},
		{"changed_credential_observation_capability", `invalid.items[1].credential.canCheck=false;`},
		{"changed_credential_observation_reason", `invalid.items[1].credential.queryUnavailableReason="temporarily unavailable";`},
		{"changed_credential_removal", `invalid.items[1].credential.removalRequestedAt="2026-11-25T00:00:00Z";`},
		{"invalid_discovery_state", `invalid.discoveryIncomplete="false";`},
		{"missing_statistics", `delete invalid.stats;`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frontendPollingRun(t, vm, `var invalid=cloneDirectory(baseline);`+tc.mutation+`
var rejected=null;try{Insights.validateAccountDirectory(invalid);}catch(error){rejected=error;}
assert(rejected?.outcome==="invalid_snapshot","invalid directory snapshot was accepted");
`)
		})
	}
}

func TestFrontendAccountDirectoryPollingReadRoutes(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryPollingFixture)
	frontendPollingRun(t, vm, `
assert(requests.length===1&&requests[0].url==="/api/account-directory?type=all&page=1&pageSize=20"&&!requests[0].options.method,"directory did not issue one read for both domains");
ok(requests[0],directorySnapshot());
`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&presented.directory.selection.length===2&&presented.jobs.length===1&&presented.selection.length===1&&presented.total===2,"typed snapshot did not publish its separate projections together");
props={...props,page:2,emailFilter:["shared@example.invalid"],directoryFilter:{type:"credentials",q:"shared",source:"sub2api",state:"available",batchId:"batch-one"}};refresh=renderDirectory();
`)
	frontendPollingRun(t, vm, `
assert(requests.length===2&&requests[1].url==="/api/account-directory/query"&&requests[1].options.method==="POST","email directory read did not use query route");
var query=JSON.parse(requests[1].options.body);
assert(query.type==="credentials"&&query.page===2&&query.pageSize===20&&query.q==="shared"&&query.source==="sub2api"&&query.state==="available"&&query.batchId==="batch-one"&&query.emails.join()===props.emailFilter.join(),"directory query omitted a selected scope or filter");
requests[1].resolve({ok:false,status:503,json:async()=>({error:"inventory unavailable",code:"credential_directory_unavailable",outcome:"not_accepted"})});
`)
	frontendPollingRun(t, vm, `
assert(!presented.connected&&presented.error==="inventory unavailable"&&presented.directory.selection.length===2&&requests.length===2,"read failure discarded verified rows or triggered an account-only fallback");
refresh=renderDirectory();assert(refresh.readFailure,"query failure was misclassified as an uncertain mutation");
unmount();assert(!timers.size,"directory query leaked its retry timer");
`)
}

func TestFrontendAccountDirectoryPollingCredentialOnlyClearsCancellation(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryPollingFixture)
	frontendPollingRun(t, vm, `ok(requests[0],{...directorySnapshot(),cancellation:{count:1,version:"active-account"}});`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&presented.stats.cancellation.version==="active-account","account cancellation was not published");
props={...props,directoryFilter:{type:"credentials"}};refresh=renderDirectory();`)
	frontendPollingRun(t, vm, `ok(requests[1],directorySnapshot([directoryCredential()],{type:"credentials"}));`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&!presented.jobs.length&&presented.directory.credentials.length===1,"credential-only directory required an account");
assert(presented.stats.cancellation===null,"credential-only directory retained authority to stop account tasks");unmount();`)
}

func TestFrontendAccountDirectoryPollingRejectsPartialPublication(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryPollingFixture)
	frontendPollingRun(t, vm, `ok(requests[0],directorySnapshot());`)
	frontendPollingRun(t, vm, `
var retained=Object.fromEntries(["jobs","selection","directory","pagination","stats","total"].map(key=>[key,presented[key]]));
var invalidDirectoryRows=[directorySnapshot(),directorySnapshot(),directorySnapshot()];
invalidDirectoryRows[0].selection[1].type="unknown";
invalidDirectoryRows[1].items[1].credential.revision=2;
invalidDirectoryRows[2].items[0].account.canDownload=true;
`)
	for i := 0; i < 3; i++ {
		if err := vm.Set("invalidDirectoryIndex", i); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, `var before=published;refresh();`)
		frontendPollingRun(t, vm, `ok(requests.at(-1),invalidDirectoryRows[invalidDirectoryIndex]);`)
		frontendPollingRun(t, vm, `
assert(published===before&&!presented.connected&&presented.error==="账号与凭证目录响应不完整","bad directory published part of its snapshot");
for(const key of Object.keys(retained))assert(presented[key]===retained[key],"bad directory replaced verified "+key);
`)
	}
	frontendPollingRun(t, vm, `refresh();`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),directorySnapshot([]));`)
	frontendPollingRun(t, vm, `assert(presented.connected&&!presented.error&&!presented.directory.items.length&&!presented.jobs.length&&!presented.selection.length&&presented.total===0,"valid empty directory did not replace retained state");unmount();assert(!timers.size,"directory rejection leaked a timer");`)
}

func TestFrontendAccountDirectoryPollingInvalidatesPreviousRender(t *testing.T) {
	for _, change := range []string{"token", "page", "type", "search", "emails", "source", "feature"} {
		for _, outcome := range []string{"success", "failure"} {
			t.Run(change+"/"+outcome, func(t *testing.T) {
				vm := frontendInsightsVM(t, "hooks/serverState.js")
				if err := vm.Set("directoryScopeChange", change); err != nil {
					t.Fatal(err)
				}
				if err := vm.Set("directoryOldOutcome", outcome); err != nil {
					t.Fatal(err)
				}
				frontendPollingRun(t, vm, accountDirectoryPollingFixture)
				frontendPollingRun(t, vm, `ok(requests[0],directorySnapshot());`)
				frontendPollingRun(t, vm, `refresh();`)
				frontendPollingRun(t, vm, `
var before=published,retained=JSON.stringify(presented);
props={...props,...({token:{token:"session-B"},page:{page:2},type:{directoryFilter:{type:"credentials"}},search:{directoryFilter:{type:"all",q:"different"}},emails:{emailFilter:["another@example.invalid"]},source:{directoryFilter:{type:"credentials",source:"cpa"}},feature:{directory:false}}[directoryScopeChange])};
refresh=renderDirectory(false);
assert(!requests[1].options.signal.aborted&&effectQueue.length,"fixture missed the render-before-cleanup boundary");
if(directoryOldOutcome==="success")ok(requests[1],directorySnapshot([directoryAccount("obsolete")]));else requests[1].reject(new Error("obsolete directory failure"));
`)
				frontendPollingRun(t, vm, `
assert(published===before&&JSON.stringify(presented)===retained,"old directory response changed the new render before effect cleanup");
for(const run of effectQueue.splice(0))run();
`)
				frontendPollingRun(t, vm, `
assert(requests.length===3,"new directory scope did not issue exactly one current read");
if(!props.directory)ok(requests[2],compactSnapshot([compactRow("current")]));
else ok(requests[2],directorySnapshot(props.directoryFilter.type==="credentials"?[directoryCredential("b".repeat(64))]:[directoryAccount("current")],{type:props.directoryFilter.type}));
`)
				frontendPollingRun(t, vm, `
assert(presented.connected&&!presented.error,"current scope did not recover from an obsolete directory read");
if(!props.directory)assert(presented.directory===null&&presented.jobs[0].id==="current","feature-off scope retained typed directory data");
else assert(presented.directory.items[0].id.includes(props.directoryFilter.type==="credentials"?"b".repeat(64):"current"),"current directory scope published wrong identity");
unmount();assert(!timers.size&&[...events.values()].every(listeners=>!listeners.size),"directory scope transition leaked polling resources");
`)
			})
		}
	}
}

func TestFrontendAccountDirectoryAcceptsActualHTTPProjection(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "directory-shared")
	if _, err := s.jobs.Submit(jobs.Spec{ID: item.ID, Email: item.Email, ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.jobs.Submit(jobs.Spec{ID: "directory-empty-email", ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	for _, directoryType := range []string{"all", "accounts", "credentials"} {
		t.Run(directoryType, func(t *testing.T) {
			response := frontendRequest(s, http.MethodGet, "/api/account-directory?type="+directoryType+"&pageSize=20", nil, "test")
			if response.Code != http.StatusOK {
				t.Fatalf("directory returned HTTP %d: %s", response.Code, response.Body.String())
			}
			vm := frontendInsightsVM(t, "hooks/serverState.js")
			for key, value := range map[string]string{"directoryJSON": response.Body.String(), "requestedType": directoryType, "sameRawID": item.ID} {
				if err := vm.Set(key, value); err != nil {
					t.Fatal(err)
				}
			}
			frontendPollingRun(t, vm, `
var actual=Insights.validateAccountDirectory(JSON.parse(directoryJSON));
assert(actual.type===requestedType&&actual.total===actual.items.length,"actual server response lost its requested directory type");
if(requestedType!=="credentials")assert(actual.jobs.length===2&&actual.accountSelection.some(item=>item.id==="directory-empty-email"&&item.email===""),"actual directory rejected a legacy empty-email account");
if(requestedType!=="accounts")assert(actual.credentials.length===1&&actual.credentialSelection[0].id===sameRawID,"actual inventory projection was rejected");
if(requestedType==="all")assert(actual.selection.some(row=>row.id==="account:"+sameRawID)&&actual.selection.some(row=>row.id==="credential:"+sameRawID),"actual directory merged the same raw identity across domains");
`)
		})
	}
}

func frontendDirectoryPresentationVM(t *testing.T, entry, globalName string) *sobek.Runtime {
	t.Helper()
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	path, err := filepath.Abs("../../web/src/" + entry)
	if err != nil {
		t.Fatal(err)
	}
	built := api.Build(api.BuildOptions{EntryPoints: []string{path}, Bundle: true, Write: false, Format: api.FormatIIFE, GlobalName: globalName, Platform: api.PlatformNeutral,
		Plugins: []api.Plugin{{Name: "directory-workspace-presentation-boundaries", Setup: func(build api.PluginBuild) {
			build.OnResolve(api.OnResolveOptions{Filter: `(^react$|^lucide-react$|\.css$|/[^/]+\.jsx$)`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				if args.Kind == api.ResolveEntryPoint || filepath.Base(args.Path) == "AccountRowActions.jsx" {
					return api.OnResolveResult{}, nil
				}
				return api.OnResolveResult{Path: args.Path, External: true}, nil
			})
		}}},
	})
	if len(built.Errors) != 0 || len(built.OutputFiles) != 1 {
		t.Fatalf("directory presentation bundle: %v", built.Errors)
	}
	// The JSX bundle records React's named exports while it initializes. Make
	// the layout hook visible before its live getter is bound by the bundle.
	frontendPollingRun(t, vm, `
React.useLayoutEffect=React.useEffect;
// File parsing belongs to the import dialog. Supply only an explicit drag
// classification so these tests can exercise workspace admission and lifetime.
var directoryPresentationRequire=require;
require=function(name){return name.endsWith("/import.jsx")?{ImportDialog:"ImportDialog",isFileDrag:event=>event.fixtureFileDrag===true,droppedFiles:event=>event.fixtureFiles||[]}:directoryPresentationRequire(name);};
function expandDirectoryActions(tree){
 if(Array.isArray(tree))return tree.map(expandDirectoryActions);
 if(!tree||typeof tree!=="object")return tree;
 if(typeof tree.type==="function"&&["AccountRowActions","RowAction"].includes(tree.type.name))return expandDirectoryActions(tree.type(tree.props));
 return tree.props?{...tree,props:{...tree.props,children:expandDirectoryActions(tree.props.children)}}:tree;
}
`)
	frontendPollingRun(t, vm, string(built.OutputFiles[0].Contents))
	return vm
}

func frontendDirectoryWorkspaceVM(t *testing.T) *sobek.Runtime {
	t.Helper()
	vm := frontendDirectoryPresentationVM(t, "components/inventory/warehouse.jsx", "Workspace")
	frontendPollingRun(t, vm, accountDirectoryFixture+`
var layoutQueue=[];
React.useLayoutEffect=(run,deps)=>{const id=hookCursor++,previous=hookSlots[id];if(!previous||deps.some((value,i)=>!Object.is(value,previous.deps[i]))){hookSlots[id]={deps,cleanup:previous?.cleanup};layoutQueue.push(()=>{hookSlots[id].cleanup?.();hookSlots[id].cleanup=run();});}};
function renderWorkspace(commit=true){
 hookCursor=0;const value=Workspace.useInventoryWorkspace(workspaceOptions);
 if(commit){for(const run of layoutQueue.splice(0))run();for(const run of effectQueue.splice(0))run();}
 return value;
}
`)
	return vm
}

const directoryWorkspaceFixture = `
var one=directoryCredential("a".repeat(64)).credential,two=directoryCredential("b".repeat(64)).credential;
var uploadReceipt={id:"original-upload",target:"cpa",configRevision:"saved-config",items:[{id:one.id,revision:1,generation:1,state:"available",scoped:false}]};
var removalReceipt={id:"original-removal",items:[{id:one.id,revision:1,state:"available"}],outcomes:{}};
var activationReceipt={state:"paused",ids:[one.id],revisions:[1],results:[]};
var recovery={uploads:{[uploadReceipt.id]:uploadReceipt},removals:{[removalReceipt.id]:removalReceipt},activation:activationReceipt,uploadSelection:new Map()};
var reloads=0,workspaceOptions={token:"session-A",active:true,recovery,preferredTarget:"cpa",list:{fresh:true,loading:false,error:"",reload:()=>{reloads++;},timeZone:"UTC",data:{items:[one],selection:[one,two],total:2,counts:{available:2}}}};
var workspace=renderWorkspace();workspace=renderWorkspace();
`

func TestFrontendAccountDirectoryCredentialSelectionInvalidationPreservesReceipts(t *testing.T) {
	for _, change := range []string{"revision", "generation", "state", "upload", "repeatUpload", "activate", "remove", "scope"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendDirectoryWorkspaceVM(t)
			if err := vm.Set("credentialChange", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, directoryWorkspaceFixture+`
workspace.toggle([one,two],true);workspace=renderWorkspace();
assert(workspace.selected.size===2&&workspace.selected.get(one.id).revision===1,"external typed selection did not enter credential workspace");
var saved=workspace.selected.get(one.id);recovery.uploadSelection.set(one.id,saved);
var updated=cloneDirectory(one);
if(credentialChange==="revision")updated.revision++;
else if(credentialChange==="generation")updated.generation++;
else if(credentialChange==="state")updated.state="paused";
else if(credentialChange==="scope")updated.scopedReferences=true;
else updated.actions[credentialChange]=!updated.actions[credentialChange];
// The changed item is off the visible page. The shared compact selection
// must still withdraw the stale pick before another command can use it.
workspaceOptions={...workspaceOptions,list:{...workspaceOptions.list,data:{...workspaceOptions.list.data,items:[two],selection:[updated,two]}}};
renderWorkspace();workspace=renderWorkspace();
assert(workspace.selected.size===1&&!workspace.selected.has(one.id)&&workspace.selected.has(two.id),"credential version/capability change left a stale selection or erased an unrelated one");
assert(workspace.changedSelections===1&&!recovery.uploadSelection.has(one.id),"credential invalidation did not withdraw persisted selection evidence");
assert(workspace.pendingUploads[uploadReceipt.id]===uploadReceipt&&workspace.unverified===activationReceipt,"selection invalidation destroyed original operation receipts");
assert(recovery.uploads[uploadReceipt.id]===uploadReceipt&&recovery.removals[removalReceipt.id]===removalReceipt&&recovery.activation===activationReceipt,"external receipt recovery changed when selection became stale");
assert(requests.length===0&&reloads===0,"external directory selection spawned another list read or replayed a mutation");
unmount();assert(!timers.size,"credential selection invalidation leaked a timer");
`)
		})
	}
}

func TestFrontendAccountDirectoryCredentialSelectionIgnoresUnverifiedAndHiddenPages(t *testing.T) {
	vm := frontendDirectoryWorkspaceVM(t)
	frontendPollingRun(t, vm, directoryWorkspaceFixture+`
workspace.toggle([one,two],true);workspace=renderWorkspace();
var selectedBefore=workspace.selected;
workspaceOptions={...workspaceOptions,list:{...workspaceOptions.list,fresh:false,error:"credential_directory_unavailable",data:{...workspaceOptions.list.data,items:[{...one,revision:2}],selection:[{...one,revision:2},two]}}};
workspace=renderWorkspace();workspace=renderWorkspace();
assert(workspace.selected===selectedBefore&&workspace.selected.size===2&&workspace.batchDisabled,"failed directory read changed selection or kept command admission");
workspaceOptions={...workspaceOptions,active:false,list:{...workspaceOptions.list,fresh:true,error:""}};
workspace=renderWorkspace();workspace=renderWorkspace();
assert(workspace.selected===selectedBefore&&!workspace.fresh&&workspace.batchDisabled,"hidden workspace consumed unowned list changes");
workspace.toggle([two],false);workspace.openUpload(null);workspace.openImport();workspace=renderWorkspace();
assert(workspace.selected===selectedBefore&&!find(workspace.dialogs,"ManualUploadDialog")&&!find(workspace.dialogs,"ImportDialog"),"hidden credential controls changed selection or opened a command");
workspaceOptions={...workspaceOptions,active:true};renderWorkspace();workspace=renderWorkspace();
assert(!workspace.selected.has(one.id)&&workspace.selected.has(two.id),"returning to verified directory did not revalidate the retained selection");
assert(workspace.pendingUploads[uploadReceipt.id]===uploadReceipt&&workspace.unverified===activationReceipt&&requests.length===0,"returning workspace lost recovery or issued a duplicate list read");
unmount();assert(!timers.size,"hidden workspace leaked a timer");
`)
}

func TestFrontendAccountDirectoryCredentialSessionRejectsRetainedCallbacks(t *testing.T) {
	vm := frontendDirectoryWorkspaceVM(t)
	frontendPollingRun(t, vm, directoryWorkspaceFixture+`
workspace.toggle([one],true);workspace=renderWorkspace();
var first=workspace;
workspaceOptions={...workspaceOptions,token:"session-B",recovery:{}};
workspace=renderWorkspace(false);
assert(!workspace.fresh&&workspace.batchDisabled,"new token rendered old credential controls as usable before layout cleanup");
first.toggle([two],true);first.openUpload(null,[Workspace.inventorySelectionItem(one)]);first.openImport();
assert(requests.length===0,"old token callback sent a credential mutation");
for(const run of layoutQueue.splice(0))run();for(const run of effectQueue.splice(0))run();
workspace=renderWorkspace();assert(!workspace.selected.size&&!find(workspace.dialogs,"ManualUploadDialog")&&!find(workspace.dialogs,"ImportDialog"),"old token callback survived cleanup");
workspaceOptions={...workspaceOptions,token:"session-A",recovery:{}};renderWorkspace();workspace=renderWorkspace();
first.toggle([one],true);first.openUpload(null,[Workspace.inventorySelectionItem(one)]);first.openImport();workspace=renderWorkspace();
assert(!workspace.selected.size&&!find(workspace.dialogs,"ManualUploadDialog")&&!find(workspace.dialogs,"ImportDialog"),"A-B-A restored permission to an earlier credential callback");
workspace.toggle([two],true);workspace=renderWorkspace();workspace.openUpload(null);workspace=renderWorkspace();
assert(workspace.selected.size===1&&workspace.selected.has(two.id)&&find(workspace.dialogs,"ManualUploadDialog"),"current token lost its own credential control permission");
assert(recovery.uploads[uploadReceipt.id]===uploadReceipt&&recovery.removals[removalReceipt.id]===removalReceipt&&recovery.activation===activationReceipt,"token change removed the earlier session's original receipt records");
assert(requests.length===0,"credential session transitions issued a duplicate external list read");
unmount();assert(!timers.size,"credential session transition leaked timers");
`)
}

func TestFrontendAccountDirectoryCredentialRowKeepsObservationsWithoutLoginCapabilities(t *testing.T) {
	vm := frontendDirectoryPresentationVM(t, "components/credential-row.jsx", "DirectoryRow")
	frontendPollingRun(t, vm, accountDirectoryFixture+`
var credential=directoryCredential("a".repeat(64),{canDownload:true,canForceRelogin:true,canResetTotp:true,plan:"team",expiresAt:"2026-12-24T00:00:00Z"}).credential;
var rowInsight={id:"credential:"+credential.id,authorizationMethod:"chatgpt",authorizationRevision:credential.authorizationRevision,canQuery:true,usage:{observedAt:"2026-12-23T01:00:00Z",windows:[{usedPercent:0}]}};
var rowQuality={id:"credential:"+credential.id,authorizationMethod:"chatgpt",authorizationRevision:credential.authorizationRevision,lastResult:{score:5,total:6,verdict:"normal",checkedAt:"2026-12-23T01:00:00Z"}};
var calls={upload:0,remove:0,details:0,usage:0,query:0,quality:0,probe:0,subscription:0},rowProps={item:credential,selected:true,selectionSupported:true,busy:false,fresh:true,qualityAvailable:true,timeZone:"UTC",pendingReason:"",
 insightEnabled:true,insightSnapshot:rowInsight,qualitySnapshot:rowQuality,qualityCanCheck:true,subscriptionAvailable:true,
 onViewInsights(){calls.usage++;},onRefreshInsights(){calls.query++;},onViewQuality(){calls.quality++;},onCheckQuality(){calls.probe++;},onRefreshSubscription(){calls.subscription++;},
 onToggleSelected(){},onUpload(){calls.upload++;},onRemove(){calls.remove++;},onDetails(){calls.details++;}};
function renderCredential(patch={}){return expandDirectoryActions(DirectoryRow.CredentialRow({...rowProps,...patch}));}
var row=renderCredential();
assert(row.props["data-entry-type"]==="credential"&&row.props["data-entry-key"]==="credential:"+credential.id,"credential row lost its typed key");
assert(content(row).includes("纯凭证"),"credential row lost its domain label");
assert(find(row,"AccountInsightSummary")?.props.snapshot===rowInsight&&find(row,"AccountQualityStatus")?.props.snapshot===rowQuality,"credential row dropped its real usage or probe history");
assert(find(row,"AccountExpiration")?.props.subject.id==="credential:"+credential.id&&!find(row,"AccountExpiration").props.subject.subscriptionExpiresAt,"credential token expiry became its subscription expiry");
var plan=find(row,"PlanBadge");assert(plan?.props.value==="team"&&plan.props.onRefresh===rowProps.onRefreshSubscription&&!plan.props.refreshDisabled,"credential plan lost its saved-authorization refresh");
assert(findMatching(row,node=>node.props?.className==="row-action-stack")&&find(row,"ActionMenu")?.props.label==="更多","credential row did not use the shared account action layout");
for(const label of ["重登授权","重置 2FA","开始授权","重新授权","设置 2FA","添加密码"]){
 const button=findButton(row,label);assert(button&&button.props.disabled&&!button.props.onClick,"credential row hid or enabled account-only action "+label);
}
for(const label of ["上传","删除","日志"]){const button=findButton(row,label);assert(button&&!button.props.disabled&&typeof button.props.onClick==="function","credential lost its inventory action "+label);button.props.onClick();}
for(const label of ["用量与状态","推理探针详情","发起推理探针","更新用量与状态"]){const button=findButton(row,label);assert(button&&!button.props.disabled&&typeof button.props.onClick==="function","credential lost observation action "+label);button.props.onClick();}
plan.props.onRefresh();assert(calls.upload===1&&calls.remove===1&&calls.details===1&&calls.usage===1&&calls.quality===1&&calls.probe===1&&calls.query===1&&calls.subscription===1&&requests.length===0,"credential observation callbacks changed inventory or login workflows");
row=renderCredential({item:{...credential,email:"",userId:"user-fallback"}});
assert(content(row).includes("user-fallback"),"credential without email lost its inventory identity label");
for(const patch of [{fresh:false},{busy:true},{selectionSupported:false},{item:{...credential,canQuery:false,canCheck:false,actions:{upload:false,activate:false,remove:false}}}]){
 const next=renderCredential(patch);
 assert(findMatching(next,node=>node.type==="input"&&node.props.type==="checkbox").props.disabled,"unavailable credential row kept its selection control");
}
row=renderCredential({fresh:false});
assert(!row.props.inert,"stale credential row blocked read-only details with a blanket inert boundary");
for(const label of ["用量与状态","推理探针详情"]){const button=findButton(row,label);assert(!button.props.disabled&&typeof button.props.onClick==="function","stale credential row blocked history "+label);}
for(const label of ["发起推理探针","更新用量与状态"])assert(findButton(row,label).props.disabled,"stale credential row enabled new observation "+label);
for(const label of ["上传","删除"]){const button=findButton(row,label);assert(button.props.disabled&&!button.props.onClick,"stale credential row admitted write "+label);}
for(const label of ["日志","查看账号信息","下载授权文件"]){const button=findButton(row,label);assert(button&&!button.props.disabled&&typeof button.props.onClick==="function","stale credential row blocked read-only action "+label);button.props.onClick();}
assert(calls.details===4&&calls.upload===1&&calls.remove===1,"stale credential reads changed write admission");
row=renderCredential({item:{...credential,canQuery:false,canCheck:false,canRefreshSubscription:false,canEditExpiration:false,queryUnavailableReason:"authorization expired"},qualityCanCheck:false});
assert(find(row,"AccountInsightSummary").props.snapshot===rowInsight&&find(row,"AccountQualityStatus").props.snapshot===rowQuality,"expired credential capability erased stored history");
for(const label of ["用量与状态","推理探针详情"])assert(!findButton(row,label).props.disabled,"expired credential lost read-only history "+label);
for(const label of ["发起推理探针","更新用量与状态"])assert(findButton(row,label).props.disabled,"expired credential admitted observation "+label);
assert(find(row,"PlanBadge").props.refreshDisabled&&!find(row,"AccountExpiration").props.onEdit,"expired credential kept metadata mutation capability");
row=renderCredential({busy:true});
for(const label of ["日志","查看账号信息","下载授权文件"]){const button=findButton(row,label);assert(button.props.disabled&&!button.props.onClick,"busy credential workspace opened a second dialog through "+label);}
assert(requests.length===0&&timers.size===0,"rendering credential row triggered background account requests");
`)
}

func TestFrontendAccountDirectoryCredentialBlockedAdmissionKeepsOriginalReceipts(t *testing.T) {
	for _, kind := range []string{"prop", "callback"} {
		t.Run(kind, func(t *testing.T) {
			vm := frontendDirectoryWorkspaceVM(t)
			if err := vm.Set("blockedKind", kind); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, directoryWorkspaceFixture+`
workspace.toggle([one],true);workspace=renderWorkspace();var retained=workspace.selected;
workspaceOptions={...workspaceOptions,...(blockedKind==="prop"?{blocked:true}:{isBlocked:()=>true})};workspace=renderWorkspace();
workspace.toggle([two],true);workspace.openImport();workspace.openUpload(null);workspace.openRemoval(null);workspace.openItem(null,one.id);workspace.activate(false);workspace=renderWorkspace();
assert(workspace.selected===retained&&!find(workspace.dialogs,"ImportDialog")&&!find(workspace.dialogs,"ManualUploadDialog")&&!find(workspace.dialogs,"InventoryRemovalDialog")&&!find(workspace.dialogs,"ItemDialog"),"blocked workspace admitted a new selection or command");
assert(workspace.pendingUploads[uploadReceipt.id]===uploadReceipt&&workspace.unverified===activationReceipt&&recovery.removals[removalReceipt.id]===removalReceipt,"blocked admission discarded unresolved operation receipts");
assert(requests.length===0&&reloads===0,"blocked credential controls dispatched or replayed a request");unmount();
`)
		})
	}
}

func TestFrontendAccountDirectoryCredentialOldDialogCannotChangeReturnedSession(t *testing.T) {
	vm := frontendDirectoryWorkspaceVM(t)
	frontendPollingRun(t, vm, directoryWorkspaceFixture+`
workspace.openUpload(null,[Workspace.inventorySelectionItem(one)]);workspace=renderWorkspace();
var old=find(workspace.dialogs,"ManualUploadDialog").props;
workspaceOptions={...workspaceOptions,token:"session-B",recovery:{}};renderWorkspace();renderWorkspace();
workspaceOptions={...workspaceOptions,token:"session-A",recovery:{}};renderWorkspace();workspace=renderWorkspace();
workspace.openUpload(null,[Workspace.inventorySelectionItem(two)]);workspace=renderWorkspace();
var current=find(workspace.dialogs,"ManualUploadDialog").props;
old.onPending("obsolete-operation",{id:"obsolete-operation",target:"cpa",configRevision:"old",items:[{id:one.id,revision:1}]});
old.onActivity(true);old.onReceipt({id:"obsolete-operation"},[Workspace.inventorySelectionItem(one)]);old.onClose();
workspace=renderWorkspace();
assert(find(workspace.dialogs,"ManualUploadDialog").props.selection===current.selection&&!workspace.isBusy(),"old dialog callback closed or blocked the returned session's current dialog");
assert(!workspace.pendingUploads["obsolete-operation"]&&!workspaceOptions.recovery.uploads?.["obsolete-operation"]&&reloads===0,"old dialog receipt entered the returned session or refreshed its directory");
assert(recovery.uploads[uploadReceipt.id]===uploadReceipt&&requests.length===0,"old callback erased original recovery or replayed an operation");
unmount();assert(!timers.size,"old dialog lifetime leaked timers");
`)
}

func TestFrontendAccountDirectorySummaryValidatesSourcesWithoutReplacingRows(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryPollingFixture)
	frontendPollingRun(t, vm, `ok(requests[0],directorySnapshot());`)
	frontendPollingRun(t, vm, `
var savedDirectory=presented.directory,savedJobs=presented.jobs,savedSelection=presented.selection;
props={...props,summaryOnly:true,directoryFilter:{type:"credentials",q:"retained-filter"}};refresh=renderDirectory();
`)
	frontendPollingRun(t, vm, `
assert(requests.length===2&&requests[1].url==="/api/account-directory/summary"&&!requests[1].options.method,"background navigation count did not use one global summary read");
ok(requests[1],directorySummary());
`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&presented.total===5&&presented.directory===savedDirectory&&presented.jobs===savedJobs&&presented.selection===savedSelection,"summary changed detail rows or applied the hidden list filter to global count");
var badSummaries=[{total:5},{...directorySummary(),type:"credentials"},{...directorySummary(),counts:{accounts:2,credentials:2,total:5}},{...directorySummary(),sources:{accounts:{included:true,available:true},credentials:{included:true,available:false}}},{...directorySummary(),discoveryIncomplete:"false"}];
`)
	for i := 0; i < 5; i++ {
		if err := vm.Set("badSummaryIndex", i); err != nil {
			t.Fatal(err)
		}
		frontendPollingRun(t, vm, `var countBefore=published;refresh();`)
		frontendPollingRun(t, vm, `ok(requests.at(-1),badSummaries[badSummaryIndex]);`)
		frontendPollingRun(t, vm, `assert(!presented.connected&&published===countBefore&&presented.total===5&&presented.directory===savedDirectory&&presented.selection===savedSelection,"invalid directory summary published a count or replaced retained detail");`)
	}
	frontendPollingRun(t, vm, `refresh();`)
	frontendPollingRun(t, vm, `ok(requests.at(-1),directorySummary("all",0,0));`)
	frontendPollingRun(t, vm, `assert(presented.connected&&presented.total===0&&presented.directory===savedDirectory,"valid explicit zero summary was lost");unmount();assert(!timers.size,"directory summary leaked polling timers");`)
}

func TestFrontendAccountDirectoryPollingRejectsDifferentResponseType(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryPollingFixture)
	frontendPollingRun(t, vm, `ok(requests[0],directorySnapshot());`)
	frontendPollingRun(t, vm, `var retained=presented.directory,before=published;props={...props,directoryFilter:{type:"credentials"}};refresh=renderDirectory();`)
	frontendPollingRun(t, vm, `ok(requests[1],directorySnapshot([directoryAccount()],{type:"accounts"}));`)
	frontendPollingRun(t, vm, `assert(!presented.connected&&presented.error==="账号与凭证目录类型不匹配"&&presented.directory===retained&&published===before,"well-formed response from a different requested type was published");unmount();assert(!timers.size,"wrong-type response leaked timers");`)
}

func frontendDirectoryAppVM(t *testing.T) *sobek.Runtime {
	t.Helper()
	return frontendAppCommandVM(t)
}

func TestFrontendAccountDirectoryAppDispatchUsesOnlyRawAccountSubset(t *testing.T) {
	// The polling decoder is covered above with actual HTTP responses. Inject
	// its already separated projections at the App's polling boundary here to
	// exercise the real command closure and receipt behavior. Browser tests
	// separately verify freshness admission of these controls.
	vm := frontendDirectoryAppVM(t)
	frontendPollingRun(t, vm, accountDirectoryFixture+`
location.hash="#accounts";render();
appState.setFeatures({accountDirectory:true,bulkActions:true,forceRelogin:true,totpReset:true,passwordAdd:true});render();
var account=directoryAccount("a".repeat(64),{canForceRelogin:true,canResetTotp:true,canAddPassword:true,canDownload:true});
var sameIdCredential=directoryCredential(account.account.id,{canDownload:true,canForceRelogin:true,canResetTotp:true}),otherCredential=directoryCredential("b".repeat(64),{canDownload:true,canForceRelogin:true,canResetTotp:true});
var typed=directorySnapshot([account,sameIdCredential,otherCredential]);
var projection={...typed,jobs:[account.account],accountSelection:[account.account],credentials:[sameIdCredential.credential,otherCredential.credential],credentialSelection:[sameIdCredential.credential,otherCredential.credential]};
accountPollingProps.setDirectory(projection);accountPollingProps.setJobs(projection.jobs);accountPollingProps.setJobSelectionIndex(projection.accountSelection);accountPollingProps.setPagination(projection.pagination);accountPollingProps.setStats(projection.stats);
appState.setSelectedJobIds(new Set([account.account.id]));inventoryWorkspace.setSelected(new Map(projection.credentials.map(item=>[item.id,item])));
var tree=render();
assert(findMatching(tree,node=>node.type==="JobRow"&&node.props.job.id===account.account.id)&&findMatching(tree,node=>node.type==="CredentialRow"&&node.props.item.id===sameIdCredential.credential.id),"App merged same-ID account and credential presentation");
assert(content(tree).includes("账号 1 / 纯凭证 2"),"mixed selection did not explain separate command scopes");
findButton(tree,"重登授权").props.onClick();
tree=render();var scope=findMatching(tree,node=>node.props?.["aria-labelledby"]==="batch-scope-title");
assert(scope&&content(scope).includes("2 条纯凭证不参与并保持勾选")&&!find(tree,"ReloginActionDialog")&&requests.length===0,"mixed account action skipped its explicit scope confirmation");
findButton(scope,"继续处理账号（1 条）").props.onClick();
var dialog=find(render(),"ReloginActionDialog");
assert(dialog?.props.action.ids.length===1&&dialog.props.action.ids[0]===account.account.id,"mixed selection gave credential or typed wrapper IDs to the account confirmation");
dialog.props.onSubmit({uploadAfterRelogin:false});
`)
	frontendPollingRun(t, vm, `
assert(requests.length===1&&requests[0].url==="/api/jobs/relogin-batch","mixed action did not dispatch exactly one account command");
var sent=JSON.parse(requests[0].options.body);
assert(sent.ids.length===1&&sent.ids[0]===account.account.id&&!sent.ids[0].includes(":"),"account command body included a credential or typed wrapper ID");
requests[0].resolve({ok:true,status:200,json:async()=>({ok:true,outcome:"queued",selected:1,queued:1,skipped:0,failed:0,unknown:0,uncertain:false,jobs:[{id:account.account.id}],failures:[]})});
`)
	frontendPollingRun(t, vm, `
render();assert(appState.selectedJobIds.size===0&&inventoryWorkspace.selected.size===2&&inventoryWorkspace.selected.has(sameIdCredential.credential.id)&&inventoryWorkspace.selected.has(otherCredential.credential.id),"account receipt cleared the credential subset of a mixed selection");
assert(requests.length===1,"mixed account receipt replayed or dispatched a credential operation");
`)
}

func TestFrontendAccountDirectoryAppPureCredentialsDisableAccountCommands(t *testing.T) {
	vm := frontendDirectoryAppVM(t)
	frontendPollingRun(t, vm, accountDirectoryFixture+`
location.hash="#accounts";render();appState.setFeatures({accountDirectory:true,bulkActions:true,forceRelogin:true,totpReset:true,totpSetup:true,passwordAdd:true,sub2apiUpload:true});render();
var entry=directoryCredential("a".repeat(64),{canDownload:true,canForceRelogin:true,canResetTotp:true,canAddPassword:true}),typed=directorySnapshot([entry],{type:"credentials"});
accountPollingProps.setDirectory({...typed,jobs:[],accountSelection:[],credentials:[entry.credential],credentialSelection:[entry.credential]});
accountPollingProps.setJobs([]);accountPollingProps.setJobSelectionIndex([]);accountPollingProps.setPagination(typed.pagination);accountPollingProps.setStats(typed.stats);
appState.setSelectedJobIds(new Set());inventoryWorkspace.setSelected(new Map([[entry.credential.id,entry.credential]]));
var tree=render();
assert(!find(tree,"JobRow")&&find(tree,"CredentialRow"),"pure credential list was rendered as an account");
for(const label of ["重登授权","重置 2FA","批量下载","批量设置 2FA","批量添加密码","批量重新授权"]){const button=findButton(tree,label);assert(button&&button.props.disabled,"pure credential selection hid or enabled account command "+label);}
assert(appState.selectedJobs.length===0&&!appState.canUploadSelected&&!appState.canDownloadSelected&&!appState.canResetTotpSelected,"forged credential capabilities reached account collection");
const selectionSummary=findMatching(tree,node=>node.props?.className==="selection-count"),actions=findMatching(tree,node=>node.props?.["aria-label"]==="账号批量操作");
assert(content(selectionSummary).includes("已选 1 条")&&actions&&!findMatching(tree,node=>node.props?.["aria-label"]==="纯凭证批量操作"),"pure credential selection lost its count or recreated a second toolbar");
const more=findMatching(actions,node=>node.type==="ActionMenu"&&node.props.ariaLabel==="打开其他批量操作菜单");
assert(more&&findButton(more,"加入自动补充库存")&&findButton(more,"暂停所选凭证"),"credential inventory actions left the shared More menu");
var inventoryCalls=[];inventoryWorkspace.openUpload=()=>inventoryCalls.push("upload");inventoryWorkspace.openRemoval=()=>inventoryCalls.push("remove");
for(const label of ["上传","删除"]){const button=findButton(actions,label);assert(button&&!button.props.disabled,"pure credential selection lost shared inventory action "+label);button.props.onClick();}
assert(inventoryCalls.join()==="upload,remove"&&requests.length===0,"pure credential shared actions dispatched an account request");
const frame=findMatching(tree,node=>node.props?.className?.includes("accounts-table-frame"));assert(frame&&!frame.props.inert,"whole directory table still blocked read-only credential details");
`)
}

const accountDirectoryMixedAppFixture = accountDirectoryFixture + `
location.hash="#accounts";render();appState.setFeatures({accountDirectory:true,bulkActions:true,forceRelogin:true,accountTrash:true,sub2apiUpload:true,cpaUpload:true});render();
var mixedAccount=directoryAccount("a".repeat(64),{canForceRelogin:true,canDownload:true}),mixedCredential=directoryCredential(mixedAccount.account.id),mixedSnapshot=directorySnapshot([mixedAccount,mixedCredential]);
accountPollingProps.setDirectory({...mixedSnapshot,jobs:[mixedAccount.account],accountSelection:[mixedAccount.account],credentials:[mixedCredential.credential],credentialSelection:[mixedCredential.credential]});
accountPollingProps.setJobs([mixedAccount.account]);accountPollingProps.setJobSelectionIndex([mixedAccount.account]);accountPollingProps.setPagination(mixedSnapshot.pagination);accountPollingProps.setStats(mixedSnapshot.stats);
appState.setSelectedJobIds(new Set([mixedAccount.account.id]));inventoryWorkspace.setSelected(new Map([[mixedCredential.credential.id,mixedCredential.credential]]));
var mixedTree=render(),mixedInventoryCalls=[];
function mixedScope(tree){return findMatching(tree,node=>node.props?.["aria-labelledby"]==="batch-scope-title");}
`

func TestFrontendAccountDirectoryMixedSharedActionsConfirmOneDomain(t *testing.T) {
	vm := frontendDirectoryAppVM(t)
	frontendPollingRun(t, vm, accountDirectoryMixedAppFixture+`
for(const [label,choice,kind] of [["上传","上传纯凭证（1 条）","upload"],["删除","删除本地凭证（1 条）","remove"]]){
 mixedTree=render();findButton(mixedTree,label).props.onClick();mixedTree=render();
 const scope=mixedScope(mixedTree);assert(scope&&content(scope).includes("1 条账号和 1 条纯凭证")&&requests.length===0,"mixed shared operation bypassed its domain choice");
 inventoryWorkspace.openUpload=(event,items)=>mixedInventoryCalls.push({kind:"upload",items});inventoryWorkspace.openRemoval=(event,items)=>mixedInventoryCalls.push({kind:"remove",items});
 findButton(scope,choice).props.onClick();render();
 const call=mixedInventoryCalls.at(-1);assert(call.kind===kind&&call.items.length===1&&call.items[0].id===mixedCredential.credential.id,"shared scope changed the original credential operation or sent account wrappers");
 assert(appState.selectedJobIds.has(mixedAccount.account.id)&&inventoryWorkspace.selected.has(mixedCredential.credential.id)&&requests.length===0,"choosing a shared scope consumed selection before its own receipt or dispatched an account request");
}
mixedTree=render();findButton(mixedTree,"上传").props.onClick();mixedTree=render();findButton(mixedScope(mixedTree),"上传账号（1 条）").props.onClick();
var accountUpload=find(render(),"ManualUploadDialog");
assert(accountUpload?.props.action.ids.join()===mixedAccount.account.id&&mixedInventoryCalls.length===2&&requests.length===0,"account upload scope did not preserve the original account target chooser");
accountUpload.props.onClose();render();assert(inventoryWorkspace.selected.has(mixedCredential.credential.id),"closing account target chooser consumed the credential selection");
`)
}

func TestFrontendAccountDirectoryMixedScopeRejectsChangedOrHiddenView(t *testing.T) {
	for _, transition := range []string{"account-selection", "credential-selection", "freshness", "hidden"} {
		t.Run(transition, func(t *testing.T) {
			vm := frontendDirectoryAppVM(t)
			if err := vm.Set("mixedTransition", transition); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, accountDirectoryMixedAppFixture+`
var retainedTrigger=findButton(mixedTree,"重登授权");retainedTrigger.props.onClick();mixedTree=render();
var retainedChoice=findButton(mixedScope(mixedTree),"继续处理账号（1 条）");assert(retainedChoice&&!retainedChoice.props.disabled,"mixed scope was not initially actionable");
if(mixedTransition==="account-selection")appState.setSelectedJobIds(new Set([mixedAccount.account.id]));
else if(mixedTransition==="credential-selection")inventoryWorkspace.setSelected(new Map([[mixedCredential.credential.id,mixedCredential.credential]]));
else if(mixedTransition==="freshness")appCommandListVerified=false;
else find(mixedTree,"AppShell").props.onNavigate("settings");
// The App harness deliberately has not run effect cleanup after this render.
mixedTree=render();retainedChoice.props.onClick();retainedTrigger.props.onClick();mixedTree=render();
assert(!find(mixedTree,"ReloginActionDialog")&&!find(mixedTree,"ManualUploadDialog")&&requests.length===0,"retained mixed-scope callback opened or dispatched a command after its rendered view was revoked");
if(mixedTransition!=="hidden")assert(findButton(mixedScope(mixedTree),"继续处理账号（1 条）").props.disabled,"changed mixed scope kept an enabled confirmation");
else assert(!inventoryWorkspaceProps.active&&!mixedScope(mixedTree),"departed account page retained an interactive scope dialog");
assert(appState.selectedJobIds.has(mixedAccount.account.id)&&inventoryWorkspace.selected.has(mixedCredential.credential.id),"rejected mixed-scope callback erased either selection domain");
`)
		})
	}
}

func TestFrontendAccountDirectoryTypedPageKeepsGlobalOrderAndSelection(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryFixture+`
var rows=[directoryCredential("a".repeat(64)),directoryAccount("first-account"),directoryCredential("b".repeat(64)),directoryAccount("second-account")];
var first=Insights.validateAccountDirectory(directorySnapshot(rows,{page:1,pageSize:2}));
var second=Insights.validateAccountDirectory(directorySnapshot(rows,{page:2,pageSize:2}));
assert(first.items.map(row=>row.id).join()===rows.slice(0,2).map(row=>row.id).join()&&second.items.map(row=>row.id).join()===rows.slice(2).map(row=>row.id).join(),"typed pages regrouped records by domain instead of retaining the server's global order");
assert(first.accountSelection.length===2&&second.accountSelection.length===2&&first.credentialSelection.length===2&&second.credentialSelection.length===2,"page change dropped either domain's off-page selection index");
assert(second.jobs.length===1&&second.jobs[0].id==="second-account"&&second.credentials.length===1&&second.credentials[0].id==="b".repeat(64),"page projections included records from another page");
var filtered=Insights.validateAccountDirectory(directorySnapshot(rows.slice(0,2),{counts:{accounts:5,credentials:4,total:9},credentialCounts:{available:4}}));
assert(filtered.total===2&&filtered.counts.total===9&&filtered.pagination.totalAll===9,"valid filtered selection was forced to equal unfiltered source counts");
`)
}

func TestFrontendAccountDirectoryCredentialDialogAdmissionIsSynchronous(t *testing.T) {
	vm := frontendDirectoryWorkspaceVM(t)
	frontendPollingRun(t, vm, directoryWorkspaceFixture+`
workspace.openImport();
assert(workspace.isOpen()&&!workspace.isBusy(),"opening an idle credential dialog did not synchronously claim modal ownership");
workspace.openUpload(null,[Workspace.inventorySelectionItem(one)]);workspace.openItem(null,one.id);workspace.openRemoval(null,[Workspace.inventorySelectionItem(one)]);workspace.toggle([one],true);
workspace=renderWorkspace();
assert(find(workspace.dialogs,"ImportDialog")&&!find(workspace.dialogs,"ManualUploadDialog")&&!find(workspace.dialogs,"ItemDialog")&&!find(workspace.dialogs,"InventoryRemovalDialog")&&!workspace.selected.size,"same-turn callbacks opened multiple credential dialogs or changed their selection");
find(workspace.dialogs,"ImportDialog").props.onClose();
assert(!workspace.isOpen(),"closing a dialog did not synchronously release modal ownership");
workspace.openUpload(null,[Workspace.inventorySelectionItem(two)]);workspace=renderWorkspace();
assert(workspace.isOpen()&&find(workspace.dialogs,"ManualUploadDialog").props.selection[0].id===two.id&&!find(workspace.dialogs,"ImportDialog"),"released dialog ownership did not admit the next intentional operation");
assert(requests.length===0&&reloads===0&&workspace.pendingUploads[uploadReceipt.id]===uploadReceipt,"modal admission replayed an operation or lost a receipt");unmount();
`)
}

func TestFrontendAccountDirectoryCredentialDragRechecksLiveBlocking(t *testing.T) {
	for _, event := range []string{"onDragEnter", "onDragOver", "onDrop"} {
		t.Run(event, func(t *testing.T) {
			vm := frontendDirectoryWorkspaceVM(t)
			if err := vm.Set("blockedDragEvent", event); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, directoryWorkspaceFixture+`
var externalBusy=false,prevented=0;
workspaceOptions={...workspaceOptions,isBlocked:()=>externalBusy};workspace=renderWorkspace();
var event={fixtureFileDrag:true,fixtureFiles:[{name:"synthetic.json"}],dataTransfer:{dropEffect:"copy"},preventDefault(){prevented++;}};
workspace.dragHandlers.onDragEnter(event);workspace=renderWorkspace();assert(workspace.dragging,"file drag did not show its initial drop state");
externalBusy=true;workspace.dragHandlers[blockedDragEvent](event);workspace=renderWorkspace();
assert(!workspace.dragging&&event.dataTransfer.dropEffect==="none"&&!workspace.isOpen()&&!find(workspace.dialogs,"ImportDialog"),"live account activity did not immediately withdraw credential drag admission");
assert(requests.length===0&&reloads===0&&prevented>=2,"blocked drag dispatched an operation or missed event cancellation");unmount();
`)
		})
	}
}

func TestFrontendAccountDirectoryRefreshRevokesCurrentRenderBeforeReadback(t *testing.T) {
	for _, action := range []string{"refresh", "invalidate"} {
		t.Run(action, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/serverState.js")
			if err := vm.Set("freshnessAction", action); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, accountDirectoryPollingFixture)
			frontendPollingRun(t, vm, `ok(requests[0],directorySnapshot());`)
			frontendPollingRun(t, vm, `
refresh=renderDirectory();assert(refresh.verified&&refresh.loaded,"fixture did not establish a rendered verified directory");
var priorRender=refresh,savedDirectory=presented.directory,savedJobs=presented.jobs,savedSelection=presented.selection,savedPublications=published;
if(freshnessAction==="refresh")refresh();else refresh.invalidate();
assert(!priorRender.verified&&priorRender.loaded,"refresh/invalidate did not synchronously revoke retained render evidence");
assert(presented.directory===savedDirectory&&presented.jobs===savedJobs&&presented.selection===savedSelection&&published===savedPublications,"revoking freshness discarded visible rows or selection");
`)
			frontendPollingRun(t, vm, `
if(freshnessAction==="invalidate"){assert(requests.length===1,"invalidation itself dispatched another read");fire(900);}
`)
			frontendPollingRun(t, vm, `
assert(requests.length===2&&!priorRender.verified,"verification did not dispatch exactly one current read");
var waitingRender=renderDirectory();assert(!waitingRender.verified,"render during verification reused old evidence");
ok(requests[1],directorySnapshot([directoryAccount(),directoryCredential("a".repeat(64),{revision:2})]));
`)
			frontendPollingRun(t, vm, `
assert(presented.directory.credentialSelection[0].revision===2&&!priorRender.verified&&!waitingRender.verified,"new readback revived a callback that still renders old rows");
refresh=renderDirectory();assert(refresh.verified&&refresh.loaded&&!priorRender.verified&&!waitingRender.verified,"current render did not exclusively adopt current readback evidence");
unmount();assert(!refresh.verified&&!timers.size,"unmount retained directory action evidence or polling timers");
`)
		})
	}
}

func TestFrontendAccountDirectoryLateReadCannotRestoreInvalidatedEvidence(t *testing.T) {
	for _, outcome := range []string{"success", "failure"} {
		t.Run(outcome, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/serverState.js")
			if err := vm.Set("lateFreshnessOutcome", outcome); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, accountDirectoryPollingFixture)
			frontendPollingRun(t, vm, `ok(requests[0],directorySnapshot());`)
			frontendPollingRun(t, vm, `refresh=renderDirectory();var priorRender=refresh,savedDirectory=presented.directory,savedSelection=presented.selection,savedPublications=published;assert(refresh.verified,"initial evidence missing");fire(900);`)
			frontendPollingRun(t, vm, `
assert(requests.length===2&&priorRender.verified,"fixture did not retain a background read with previous rendered evidence");
refresh();assert(!priorRender.verified,"explicit refresh left the pending earlier read's evidence usable in the same turn");
if(lateFreshnessOutcome==="success")ok(requests[1],directorySnapshot([directoryAccount(),directoryCredential("a".repeat(64),{revision:999})]));
else requests[1].resolve({ok:false,status:403,json:async()=>({error:"obsolete denial"})});
`)
			frontendPollingRun(t, vm, `
assert(!priorRender.verified&&published===savedPublications&&presented.directory===savedDirectory&&presented.selection===savedSelection&&presented.connected&&!presented.error,"obsolete read restored freshness, published rows or reported an obsolete refusal");
fire(0);
`)
			frontendPollingRun(t, vm, `
assert(requests.length===3,"coalesced current verification was lost or duplicated after the obsolete read");
var waitingRender=renderDirectory();ok(requests[2],directorySnapshot([directoryAccount(),directoryCredential("a".repeat(64),{revision:2})]));
`)
			frontendPollingRun(t, vm, `
assert(!priorRender.verified&&!waitingRender.verified&&presented.directory.credentialSelection[0].revision===2,"current response unlocked an earlier render before its replacement");
refresh=renderDirectory();assert(refresh.verified&&requests.length===3,"current readback did not recover action evidence exactly once");unmount();assert(!timers.size,"late read recovery leaked timers");
`)
		})
	}
}

func TestFrontendAccountDirectoryFailureAndSuspensionRevokeRetainedEvidence(t *testing.T) {
	for _, failure := range []string{"unauthorized", "server_error", "unavailable", "invalid", "hidden", "offline"} {
		t.Run(failure, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/serverState.js")
			if err := vm.Set("freshnessFailure", failure); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, accountDirectoryPollingFixture)
			frontendPollingRun(t, vm, `ok(requests[0],directorySnapshot());`)
			frontendPollingRun(t, vm, `refresh=renderDirectory();var priorRender=refresh,savedDirectory=presented.directory,savedSelection=presented.selection,savedPublications=published;assert(refresh.verified,"initial evidence missing");fire(900);`)
			frontendPollingRun(t, vm, `
assert(requests.length===2&&priorRender.verified,"fixture did not begin an ordinary background poll");
if(freshnessFailure==="hidden"||freshnessFailure==="offline"){
 if(freshnessFailure==="hidden"){document.hidden=true;fireEvent("document:visibilitychange");}else{navigator.onLine=false;fireEvent("window:offline");}
 assert(!priorRender.verified&&requests[1].options.signal.aborted&&!timers.size,"suspension did not immediately withdraw retained evidence and stop its read");
 ok(requests[1],directorySnapshot([directoryAccount(),directoryCredential("a".repeat(64),{revision:999})]));
}else if(freshnessFailure==="invalid"){
 var malformed=directorySnapshot();malformed.items[1].credential.revision=999;ok(requests[1],malformed);
}else requests[1].resolve({ok:false,status:freshnessFailure==="unauthorized"?401:freshnessFailure==="server_error"?500:503,json:async()=>({error:"directory verification unavailable"})});
`)
			frontendPollingRun(t, vm, `
assert(!priorRender.verified&&published===savedPublications&&presented.directory===savedDirectory&&presented.selection===savedSelection,"failed or suspended read restored old eligibility or changed retained rows");
refresh=renderDirectory();assert(!refresh.verified,"rerender after failed verification treated retained rows as current");
if(freshnessFailure==="hidden"){document.hidden=false;fireEvent("document:visibilitychange");}
else if(freshnessFailure==="offline"){navigator.onLine=true;fireEvent("window:online");}
else if(["server_error","unavailable","invalid"].includes(freshnessFailure))fire(1800);
else refresh();
`)
			frontendPollingRun(t, vm, `assert(requests.length===3,"verification recovery dispatched an unexpected number of reads");ok(requests[2],directorySnapshot([directoryAccount(),directoryCredential("a".repeat(64),{revision:2})]));`)
			frontendPollingRun(t, vm, `
assert(!refresh.verified&&!priorRender.verified,"recovery response unlocked an old render before new rows rendered");
refresh=renderDirectory();assert(refresh.verified&&!priorRender.verified&&presented.connected&&!presented.error&&presented.directory.credentialSelection[0].revision===2,"verified current render did not exclusively recover from failure or suspension");
unmount();assert(!timers.size&&[...events.values()].every(listeners=>!listeners.size),"verification recovery leaked timers or listeners");
`)
		})
	}
}

func TestFrontendAccountDirectoryOldScopeCannotRevokeCurrentEvidence(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryPollingFixture)
	frontendPollingRun(t, vm, `ok(requests[0],directorySnapshot());`)
	frontendPollingRun(t, vm, `refresh=renderDirectory();var firstSession=refresh;assert(firstSession.verified,"first session not verified");props={...props,token:"session-B"};refresh=renderDirectory(false);assert(!firstSession.verified&&!refresh.verified,"scope render retained the earlier token's action evidence");for(const run of effectQueue.splice(0))run();`)
	frontendPollingRun(t, vm, `ok(requests[1],directorySnapshot([directoryAccount(),directoryCredential("a".repeat(64),{revision:2})]));`)
	frontendPollingRun(t, vm, `refresh=renderDirectory();var secondSession=refresh;assert(secondSession.verified,"second session not verified");props={...props,token:"session-A"};refresh=renderDirectory();`)
	frontendPollingRun(t, vm, `ok(requests[2],directorySnapshot([directoryAccount(),directoryCredential("a".repeat(64),{revision:3})]));`)
	frontendPollingRun(t, vm, `
refresh=renderDirectory();assert(refresh.verified&&!firstSession.verified&&!secondSession.verified,"returned token borrowed action evidence from an earlier scope");
var savedDirectory=presented.directory,savedSelection=presented.selection,savedPublications=published,savedTimers=timers.size;
firstSession();firstSession.invalidate();secondSession();secondSession.invalidate();
assert(refresh.verified&&requests.length===3&&timers.size===savedTimers&&published===savedPublications&&presented.directory===savedDirectory&&presented.selection===savedSelection,"retained old callbacks revoked or refreshed the returned token's current evidence");
unmount();assert(!refresh.verified&&!timers.size,"old scope test leaked evidence or timers");
`)
}

func TestFrontendAccountDirectoryAppCredentialFreshnessStaysBoundToRenderedSnapshot(t *testing.T) {
	vm := frontendAppVM(t, api.Plugin{Name: "directory-app-freshness-boundary", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: `/hooks/serverState\.js$`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			return api.OnResolveResult{Path: args.Path, Namespace: "directory-app-freshness"}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "directory-app-freshness"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			source := `export function useAccountPolling(props){globalThis.accountPollingProps=props;return globalThis.directoryRefresh;} export function useMonitorPolling(){return "";} export function useLatestRead(){return ()=>{};}`
			return api.OnLoadResult{Contents: &source, Loader: api.LoaderJS}, nil
		})
	}})
	frontendPollingRun(t, vm, accountDirectoryFixture+`
var readEvidence={first:true,second:true},reloadCalls=[];
function renderEvidence(name){const value=()=>{reloadCalls.push(name);readEvidence[name]=false;};value.loaded=true;Object.defineProperty(value,"verified",{get:()=>readEvidence[name]});return value;}
var directoryRefresh=renderEvidence("first");
location.hash="#accounts";render();appState.setFeatures({accountDirectory:true,bulkActions:true});render();
function publishCredentialPage(revision){
 const row=directoryCredential("a".repeat(64),{revision}),typed=directorySnapshot([row]);
 accountPollingProps.setDirectory({...typed,jobs:[],accountSelection:[],credentials:[row.credential],credentialSelection:[row.credential]});
 accountPollingProps.setJobs([]);accountPollingProps.setJobSelectionIndex([]);accountPollingProps.setPagination(typed.pagination);accountPollingProps.setStats(typed.stats);
}
publishCredentialPage(1);render();var earlierList=inventoryWorkspaceProps.list;
assert(earlierList.fresh&&!earlierList.loading&&earlierList.data.items[0].revision===1,"App did not bind the workspace to its rendered credential snapshot");
earlierList.reload();
assert(!earlierList.fresh&&earlierList.loading&&earlierList.data.items[0].revision===1&&reloadCalls.join()==="first","retained credential list kept freshness until a React render or discarded its prior rows");
directoryRefresh=renderEvidence("second");publishCredentialPage(2);render();var currentList=inventoryWorkspaceProps.list;
assert(currentList!==earlierList&&currentList.fresh&&currentList.data.items[0].revision===2&&!earlierList.fresh&&earlierList.loading,"new polling evidence was borrowed by the previous credential snapshot");
earlierList.reload();
assert(reloadCalls.join()==="first,second"&&!currentList.fresh&&!earlierList.fresh,"retained recovery reload missed the current read or granted fresh evidence to old data");
assert(currentList.data.items[0].revision===2&&earlierList.data.items[0].revision===1&&requests.length===0,"credential freshness adapter merged snapshots or dispatched an unrelated operation");
`)
}

func frontendDirectoryImportAppVM(t *testing.T) *sobek.Runtime {
	t.Helper()
	vm := frontendAppVM(t, api.Plugin{Name: "directory-import-app-effects", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: `^react$`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			if filepath.Base(args.Importer) == "app.jsx" {
				return api.OnResolveResult{Path: "directory-import-app-effects", Namespace: "directory-import-app-effects"}, nil
			}
			return api.OnResolveResult{}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "directory-import-app-effects"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			source := `export {default,useCallback,useMemo,useRef,useState} from "react"; export function useEffect(run,deps){return globalThis.directoryImportEffect(run,deps);}`
			return api.OnLoadResult{Contents: &source, Loader: api.LoaderJS}, nil
		})
	}})
	frontendPollingRun(t, vm, `
var appEffects=[];
window.addEventListener=()=>{};window.removeEventListener=()=>{};
function directoryImportEffect(run,deps){const id=hookCursor++,prior=hookSlots[id];if(!prior||deps.some((value,i)=>!Object.is(value,prior.deps[i]))){hookSlots[id]={deps,cleanup:prior?.cleanup};appEffects.push(()=>{hookSlots[id].cleanup?.();hookSlots[id].cleanup=run();});}}
function renderImportApp(commit=true){const tree=render();if(commit)for(const effect of appEffects.splice(0))effect();return tree;}
function importShell(tree){return findMatching(tree,node=>node.type==="section"&&node.props["aria-labelledby"]==="batch-title");}
function importFormat(tree){return findMatching(tree,node=>node.type==="select"&&node.props["aria-label"]==="导入格式");}
function accountImportForm(tree){return findMatching(tree,node=>node.type==="form"&&node.props["aria-label"]==="账号资料导入");}
function chooseImportFormat(value){const selector=importFormat(renderImportApp());selector.props.onChange({target:{value}});return renderImportApp();}
location.hash="#accounts";renderImportApp();appState.setFeatures({accountDirectory:true,bulkActions:true});renderImportApp();
`)
	return vm
}

func TestFrontendAccountDirectoryUnifiedImportKeepsOneShellAndDraft(t *testing.T) {
	vm := frontendDirectoryImportAppVM(t)
	frontendPollingRun(t, vm, `
findButton(renderImportApp(),"批量导入").props.onClick();
var draft="draft@example.invalid----  preserve private spaces  ";
findMatching(renderImportApp(),node=>node.props?.id==="batch-input").props.onChange({target:{value:draft}});
var before=renderImportApp(),originalForm=accountImportForm(before),selector=importFormat(before);
assert(importShell(before)?.props.role==="dialog"&&selector&&!selector.props.disabled&&findMatching(selector,node=>node.type==="option"&&node.props.value==="credential-json"),"single import shell omitted its credential format");
var tree=chooseImportFormat("credential-json"),pane=find(tree,"InventoryImportBoundary");
assert(importShell(tree)&&accountImportForm(tree).props.hidden&&pane?.props.embedded&&pane.props.active&&pane.props.canAct(),"credential format replaced the shell or did not admit its embedded pane");
originalForm.props.onSubmit({preventDefault(){}});
assert(requests.length===0,"hidden account form admitted a retained submit callback");
tree=chooseImportFormat("account");var hiddenPane=find(tree,"InventoryImportBoundary");
assert(hiddenPane&&!hiddenPane.props.active&&!hiddenPane.props.canAct()&&!pane.props.canAct()&&!accountImportForm(tree).props.hidden,"format change unmounted the credential boundary or kept its submission permission");
assert(findMatching(tree,node=>node.props?.id==="batch-input").props.value===draft,"format browsing erased the private account draft");
tree=chooseImportFormat("credential-json");
assert(find(tree,"InventoryImportBoundary").props.canAct()&&pane.props.canAct()&&requests.length===0,"returning to the same import scope lost its own credential admission or sent a request");
`)
}

func TestFrontendAccountDirectoryUnifiedImportRejectsBusyFormatChanges(t *testing.T) {
	for _, mode := range []string{"account", "credential"} {
		t.Run(mode, func(t *testing.T) {
			vm := frontendDirectoryImportAppVM(t)
			if err := vm.Set("busyImportMode", mode); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
findButton(renderImportApp(),"批量导入").props.onClick();
var draft="busy@example.invalid----  private spaces  ";findMatching(renderImportApp(),node=>node.props?.id==="batch-input").props.onChange({target:{value:draft}});
var tree=renderImportApp(),textForm=accountImportForm(tree),selector=importFormat(tree);
if(busyImportMode==="account"){
 textForm.props.onSubmit({preventDefault(){}});selector.props.onChange({target:{value:"credential-json"}});
 tree=renderImportApp();
 assert(requests.length===1&&requests[0].url==="/api/jobs/batch"&&importFormat(tree).props.value==="auto"&&importFormat(tree).props.disabled&&!find(tree,"InventoryImportBoundary"),"same-turn account write lost format ownership");
 requests[0].resolve({ok:true,status:201,json:async()=>({ok:true,outcome:"completed",selected:1,completed:1,created:1,updated:0,failed:0,unknown:0,unprocessed:0,uncertain:false,jobs:[{id:"busy-import",email:"busy@example.invalid",status:"imported"}]})});
}else{
 tree=chooseImportFormat("credential-json");selector=importFormat(tree);var pane=find(tree,"InventoryImportBoundary");
 inventoryWorkspaceProps.onActivity(true);selector.props.onChange({target:{value:"auto"}});textForm.props.onSubmit({preventDefault(){}});
 tree=renderImportApp();
 assert(importFormat(tree).props.value==="credential-json"&&importFormat(tree).props.disabled&&!pane.props.canAct()&&requests.length===0,"credential request failed to retain format ownership or block hidden account submit");
 inventoryWorkspaceProps.onActivity(false);tree=renderImportApp();
 assert(!importFormat(tree).props.disabled&&find(tree,"InventoryImportBoundary").props.canAct(),"settled credential activity kept the shared shell blocked");
 tree=chooseImportFormat("auto");assert(findMatching(tree,node=>node.props?.id==="batch-input").props.value===draft,"credential completion discarded the retained account draft");
}
`)
			frontendPollingRun(t, vm, `
var settled=renderImportApp();renderImportApp();
assert(requests.length===(busyImportMode==="account"?1:0),"busy import transition replayed an operation");
assert(busyImportMode!=="account"||!importShell(settled)&&!find(settled,"InventoryImportBoundary"),"rejected format switch was queued and reopened credential import after account completion");
`)
		})
	}
}

func TestFrontendAccountDirectoryUnifiedImportRejectsRetainedScopeCallbacks(t *testing.T) {
	for _, transition := range []string{"replacement", "token"} {
		t.Run(transition, func(t *testing.T) {
			vm := frontendDirectoryImportAppVM(t)
			if err := vm.Set("importTransition", transition); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
var opener=findButton(renderImportApp(),"批量导入");opener.props.onClick();
findMatching(renderImportApp(),node=>node.props?.id==="batch-input").props.onChange({target:{value:"old@example.invalid---- old private draft "}});
var oldTree=chooseImportFormat("credential-json"),oldPane=find(oldTree,"InventoryImportBoundary"),oldFormat=importFormat(oldTree),oldForm=accountImportForm(oldTree),oldInput=findMatching(oldTree,node=>node.props?.id==="batch-input");
assert(oldPane.props.canAct(),"old credential scope never became active");
if(importTransition==="replacement"){
 // Close and re-open in one turn, before App can commit an intermediate shell.
 findMatching(importShell(oldTree),node=>node.type==="button"&&node.props.title==="关闭").props.onClick();opener.props.onClick();
}else{
 appState.setToken("replacement-token");renderImportApp();appState.setToken("synthetic-console-token");renderImportApp();findButton(renderImportApp(),"批量导入").props.onClick();
}
var replacementDraft="new@example.invalid----  new private draft  ";findMatching(renderImportApp(),node=>node.props?.id==="batch-input").props.onChange({target:{value:replacementDraft}});
var currentTree=chooseImportFormat("credential-json"),currentPane=find(currentTree,"InventoryImportBoundary");
assert(currentPane.props.canAct()&&!oldPane.props.canAct(),"new batch scope revived the prior credential pane's command ownership");
oldFormat.props.onChange({target:{value:"auto"}});oldForm.props.onSubmit({preventDefault(){}});oldInput.props.onChange({target:{value:"obsolete private input"}});oldPane.props.onClose();
currentTree=renderImportApp();renderImportApp();
assert(importShell(currentTree)&&importFormat(currentTree).props.value==="credential-json"&&findMatching(currentTree,node=>node.props?.id==="batch-input").props.value===replacementDraft,"old import callback changed the replacement shell, format, or private draft");
assert(requests.length===0&&!oldPane.props.canAct()&&find(currentTree,"InventoryImportBoundary").props.canAct(),"retained import callbacks sent a request or took over replacement admission");
`)
		})
	}
}

func TestFrontendAccountDirectoryCredentialEmbeddedImportUsesHostAdmission(t *testing.T) {
	vm := frontendDirectoryWorkspaceVM(t)
	frontendPollingRun(t, vm, directoryWorkspaceFixture+`
var hostOpenings=[],hostCloses=0,hostCurrent=true,files=[{name:"synthetic.json"}];
workspaceOptions={...workspaceOptions,onOpenImport:received=>{hostOpenings.push(received);return true;}};workspace=renderWorkspace();
workspace.openImport(files);workspace=renderWorkspace();
assert(hostOpenings.length===1&&hostOpenings[0]===files&&!workspace.isOpen()&&!find(workspace.dialogs,"ImportDialog"),"shared import host acquired a second workspace modal or lost its dropped files");
var pane=workspace.renderImport({embedded:true,active:true,initialFiles:files,canAct:()=>hostCurrent,onClose:()=>hostCloses++});
assert(pane?.type==="ImportDialog"&&pane.props.embedded&&pane.props.active&&pane.props.initialFiles===files&&pane.props.canAct(),"workspace did not retain the original importer behind the embedded boundary");
hostCurrent=false;assert(!pane.props.canAct(),"retained embedded pane ignored its live host scope guard");
hostCurrent=true;workspaceOptions={...workspaceOptions,active:false};workspace=renderWorkspace(false);
assert(!pane.props.canAct(),"page departure admitted an embedded operation before effect cleanup");
for(const run of layoutQueue.splice(0))run();for(const run of effectQueue.splice(0))run();
workspaceOptions={...workspaceOptions,active:true,token:"session-B",recovery:{}};workspace=renderWorkspace();workspace=renderWorkspace();
pane.props.onClose();assert(!pane.props.canAct()&&hostCloses===0,"old token embedded callback closed the current host");
assert(recovery.uploads[uploadReceipt.id]===uploadReceipt&&recovery.removals[removalReceipt.id]===removalReceipt&&requests.length===0,"embedding or changing scope altered original receipts or submitted work");unmount();
`)
}

func TestFrontendAccountDirectoryGlobalCountSurvivesTypeFilters(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryPollingFixture)
	frontendPollingRun(t, vm, `
var accountRows=[directoryAccount("one"),directoryAccount("two")],credentialRows=["a","b","c"].map(id=>directoryCredential(id.repeat(64)));
assert(presented.total===null,"unread directory reported an invented zero count");
ok(requests[0],directorySnapshot([...accountRows,...credentialRows]));
`)
	frontendPollingRun(t, vm, `
assert(presented.total===5&&presented.pagination.total===5,"initial all-source global count was not published");
props={...props,directoryFilter:{type:"credentials"}};refresh=renderDirectory();
assert(presented.total===5,"type browsing discarded known global source counts");
`)
	frontendPollingRun(t, vm, `ok(requests[1],directorySnapshot(credentialRows,{type:"credentials"}));`)
	frontendPollingRun(t, vm, `
assert(presented.total===5&&presented.pagination.total===3&&presented.directory.counts.accounts===null&&!presented.directory.sources.accounts.included,"credential-only page changed the global count or falsely declared the account source observed");
props={...props,directoryFilter:{type:"accounts"}};refresh=renderDirectory();
`)
	frontendPollingRun(t, vm, `ok(requests[2],directorySnapshot(accountRows,{type:"accounts"}));`)
	frontendPollingRun(t, vm, `
assert(presented.total===5&&presented.pagination.total===2&&presented.directory.counts.credentials===null&&!presented.directory.sources.credentials.included,"account-only page changed the global count or borrowed credential rows");
assert(requests.length===3&&requests.every(request=>!request.options.method)&&timers.size===1,"keeping a global count added a source read, mutation or timer");
unmount();assert(!timers.size&&[...events.values()].every(listeners=>!listeners.size),"global count tracking retained polling resources");
`)
}

func TestFrontendAccountDirectoryGlobalCountTracksSummaryAndExplicitZero(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryPollingFixture)
	frontendPollingRun(t, vm, `ok(requests[0],directorySnapshot());`)
	frontendPollingRun(t, vm, `var savedDirectory=presented.directory;props={...props,summaryOnly:true};refresh=renderDirectory();`)
	frontendPollingRun(t, vm, `assert(requests[1].url==="/api/account-directory/summary","hidden view did not use the single global summary");ok(requests[1],directorySummary("all",4,3));`)
	frontendPollingRun(t, vm, `
assert(presented.total===7&&presented.directory===savedDirectory,"valid summary did not update both global sources without replacing detail");
refresh();
`)
	frontendPollingRun(t, vm, `var badSummary=directorySummary("all",6,3);badSummary.sources.credentials.available=false;ok(requests[2],badSummary);`)
	frontendPollingRun(t, vm, `
assert(presented.total===7&&!presented.connected,"invalid summary changed the visible global count");
props={...props,summaryOnly:false,directoryFilter:{type:"credentials"}};refresh=renderDirectory();
`)
	frontendPollingRun(t, vm, `ok(requests[3],directorySnapshot(["a","b","c"].map(id=>directoryCredential(id.repeat(64))),{type:"credentials"}));`)
	frontendPollingRun(t, vm, `
assert(presented.total===7&&presented.connected&&presented.pagination.total===3,"invalid summary poisoned cached account count or omitted source null erased the last verified count");
refresh();
`)
	frontendPollingRun(t, vm, `ok(requests[4],directorySnapshot([],{type:"credentials"}));`)
	frontendPollingRun(t, vm, `
assert(presented.total===4&&presented.pagination.total===0,"explicit credential zero was treated as missing and retained stale stock");
props={...props,directoryFilter:{type:"accounts"}};refresh=renderDirectory();
`)
	frontendPollingRun(t, vm, `ok(requests[5],directorySnapshot([],{type:"accounts"}));`)
	frontendPollingRun(t, vm, `assert(presented.total===0,"two verified empty sources did not publish explicit global zero");props={...props,summaryOnly:true};refresh=renderDirectory();`)
	frontendPollingRun(t, vm, `ok(requests[6],directorySummary("all",0,2));`)
	frontendPollingRun(t, vm, `
assert(presented.total===2&&presented.pagination.total===0,"later summary did not replace both source counts while retaining the visible detail page");
assert(requests.length===7&&timers.size===1,"summary/count reconciliation added an extra request or timer");unmount();assert(!timers.size,"summary/count tracking leaked a timer");
`)
}

func TestFrontendAccountDirectoryGlobalCountDoesNotCrossContexts(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/serverState.js")
	frontendPollingRun(t, vm, accountDirectoryFixture+accountDirectoryPollingSetup+`
props={...props,directoryFilter:{type:"credentials"}};var refresh=renderDirectory();
assert(presented.total===null,"first single-source context displayed a prior or zero global count");
`)
	frontendPollingRun(t, vm, `ok(requests[0],directorySnapshot(["a","b","c"].map(id=>directoryCredential(id.repeat(64))),{type:"credentials"}));`)
	frontendPollingRun(t, vm, `
assert(presented.connected&&presented.total===null&&presented.pagination.total===3,"one observed source was presented as a complete global count");
props={...props,directoryFilter:{type:"accounts"}};refresh=renderDirectory();
`)
	frontendPollingRun(t, vm, `ok(requests[1],directorySnapshot([directoryAccount("one"),directoryAccount("two")],{type:"accounts"}));`)
	frontendPollingRun(t, vm, `
assert(presented.total===5,"same-session complementary source did not complete the global count");
props={...props,token:"session-B",directoryFilter:{type:"credentials"}};refresh=renderDirectory();
assert(presented.total===null,"new token retained the earlier global count while its first read was pending");
`)
	frontendPollingRun(t, vm, `ok(requests[2],directorySnapshot([],{type:"credentials"}));`)
	frontendPollingRun(t, vm, `
assert(presented.total===null&&presented.pagination.total===0,"new token's empty credential source borrowed the old account count or invented a complete zero");
props={...props,token:"session-A"};refresh=renderDirectory();assert(presented.total===null,"A-B-A restored the original token's old source counts");
`)
	frontendPollingRun(t, vm, `ok(requests[3],directorySnapshot([],{type:"credentials"}));`)
	frontendPollingRun(t, vm, `assert(presented.total===null,"returned token reused an account source it has not observed in the new context");props={...props,directoryFilter:{type:"accounts"}};refresh=renderDirectory();`)
	frontendPollingRun(t, vm, `ok(requests[4],directorySnapshot([],{type:"accounts"}));`)
	frontendPollingRun(t, vm, `assert(presented.total===0,"new context did not admit its own explicit complete zero");props={...props,directory:false};refresh=renderDirectory();`)
	frontendPollingRun(t, vm, `ok(requests[5],compactSnapshot([compactRow("legacy-one"),compactRow("legacy-two")]));`)
	frontendPollingRun(t, vm, `
assert(presented.total===2&&presented.directory===null,"feature-off legacy count contract changed");
props={...props,directory:true,directoryFilter:{type:"credentials"}};refresh=renderDirectory();assert(presented.total===null,"directory reactivation borrowed a legacy or former directory total");
`)
	frontendPollingRun(t, vm, `ok(requests[6],directorySnapshot([directoryCredential()],{type:"credentials"}));`)
	frontendPollingRun(t, vm, `assert(presented.total===null,"directory reactivation borrowed a formerly observed account source");props={...props,directoryFilter:{type:"accounts"}};refresh=renderDirectory();`)
	frontendPollingRun(t, vm, `ok(requests[7],directorySnapshot([directoryAccount("current")],{type:"accounts"}));`)
	frontendPollingRun(t, vm, `
assert(presented.total===2&&presented.pagination.total===1&&requests.length===8&&timers.size===1,"current context did not complete its own count or issued extra reconciliation work");
unmount();assert(!timers.size&&[...events.values()].every(listeners=>!listeners.size),"count context transitions leaked resources");
`)
}
