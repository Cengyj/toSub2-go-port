package console

import (
	"path/filepath"
	"testing"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/grafana/sobek"
)

func TestFrontendAccountSelectionDoesNotFollowReusedIDAcrossPages(t *testing.T) {
	for _, change := range []string{"created", "email", "case", "metadata", "operation", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			if err := vm.Set("change", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
prepareBatch();
appState.setFeatures({bulkActions:true,sourceExport:true});
const rows=appState.jobSelectionIndex;
appState.setJobs([rows[2]]);appState.setPage(2);
const priorButton=findButton(render(),"导出原始信息");
const patch={
 created:{createdAt:"2026-12-10T00:00:00.000000001Z"},email:{email:"other@example.invalid"},
 case:{email:" QUEUED@synthetic.invalid "},metadata:{manualExpiresAt:"2026-12-28T00:00:00Z"},
 operation:{lastOperationAt:"2026-12-23T10:00:00Z"},unchanged:{},
}[change];
const replaced=change==="created"||change==="email";
appState.setJobSelectionIndex([{...rows[0],...patch},rows[1],rows[2]]);
const tree=render();
assert(appState.selectedJobIds.has("queued")===!replaced&&appState.selectedJobIds.size===(replaced?2:3),"a checked off-page ID moved to a replacement or unrelated edit cleared it");
assert(appState.selectedJobs.length===appState.selectedJobIds.size&&appState.selectedJobs.every(row=>appState.selectedJobIds.has(row.id)),"new directory and checked capabilities were published in separate renders");
if(replaced){
 priorButton.props.onClick();
 assert(!requests.length&&content(tree).includes("已取消勾选"),"old selection still dispatched after replacement or the warning was missing");
 appState.setJobSelectionIndex(rows);render();
 assert(!appState.selectedJobIds.has("queued"),"returning to the old identity implicitly reselected it");
}
findButton(render(),"导出原始信息").props.onClick();
assert(requests.length===1&&requests[0].url==="/api/jobs/export-source","current selection could not be exported");
const body=JSON.parse(requests[0].options.body);
assert(body.ids.join()===(replaced?"failed,skipped":"queued,failed,skipped")&&body.accounts.map(row=>row.id).join()===body.ids.join(),"unconfirmed off-page replacement reached the export request");
`)
		})
	}
}

func TestFrontendRetainedAccountRowChecksIdentityBeforeOpening(t *testing.T) {
	for _, change := range []string{"created", "email", "operation", "attempt", "metadata", "other"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			if err := vm.Set("change", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `location.hash="#accounts";`)
			loadAppSettings(t, vm, "sub2api")
			frontendPollingRun(t, vm, `
prepareBatch();
appState.setFeatures({...appState.features,sub2apiUpload:true,accountTrash:true});
const original=find(render(),"JobRow").props;
const patch={created:{createdAt:"2026-12-10T00:00:00.000000001Z"},email:{email:"replacement@example.invalid"},
 operation:{lastOperationAt:"2026-12-15T08:00:00Z"},attempt:{attempt:2},metadata:{manualExpiresAt:"2026-12-30T00:00:00Z"},other:{createdAt:"2026-12-23T08:00:00Z"}}[change];
const next=appState.jobs.map((row,i)=>i===(change==="other"?1:0)?{...row,...patch}:row);
appState.setJobs(next);appState.setJobSelectionIndex(next);render();
if(change!=="metadata"&&change!=="other"){
 original.onUpload();original.onDownload();original.onRelogin();original.onSetupTotp(true);original.onToggleSelected();
 const stale=render();
 assert(!requests.length&&!find(stale,"DownloadFormatDialog")&&!find(stale,"ReloginActionDialog")&&!find(stale,"TotpActionDialog"),"retained row callback targeted the new account or operation");
 assert(!original.isStateVerified()&&appState.selectedJobIds.has("queued")===(change==="operation"||change==="attempt"),"old row retained permission or toggled the new row");
 find(stale,"JobRow").props.onUpload();
}else{
 assert(original.isStateVerified(),"unrelated change invalidated the row");
 original.onUpload();
}
assert(requests.length===1&&JSON.parse(requests[0].options.body).accounts[0].createdAt===next[0].createdAt,"current row action did not recover");
`)
		})
	}
}

// A typed selection contains every matching row, including those on other
// pages. Older inventory pages expose only items and cannot prove absence.
func TestFrontendAccountDirectoryCredentialDisappearsFromSelection(t *testing.T) {
	vm := frontendDirectoryWorkspaceVM(t)
	frontendPollingRun(t, vm, directoryWorkspaceFixture+`
workspace.toggle([one,two],true);workspace=renderWorkspace();
recovery.uploadSelection.set(one.id,workspace.selected.get(one.id));
function replacePage(items,selection,fresh=true){
 workspaceOptions.list={...workspaceOptions.list,fresh,data:{items,selection,total:selection?.length??2}};
 renderWorkspace();workspace=renderWorkspace();
}
replacePage([two],[one,two]);
assert(workspace.selected.size===2,"off-page credential lost despite presence in full index");
replacePage([two],undefined);
assert(workspace.selected.size===2,"partial inventory page falsely disproved the selection");
replacePage([two],[two],false);
assert(workspace.selected.size===2&&workspace.batchDisabled,"invalid read changed selection or granted a command");
replacePage([two],[two]);
assert(workspace.selected.size===1&&workspace.selected.has(two.id)&&!recovery.uploadSelection.has(one.id),"full index no longer includes the credential, but it can still be selected for a new command");
assert(workspace.changedSelections===1&&workspace.unverified===activationReceipt&&workspace.pendingUploads[uploadReceipt.id]===uploadReceipt&&recovery.removals[removalReceipt.id]===removalReceipt,"selection pruning erased an unrelated choice or earlier receipt");
replacePage([],[]);
assert(!workspace.selected.size&&workspace.batchDisabled&&workspace.changedSelections===2,"verified empty index retained stale choices");
assert(!requests.length&&!reloads,"selection pruning sent an extra request");unmount();
`)
}

// Run each real confirmation against the props from the real warehouse hook.
// Keep dialog hooks separate while allowing a retained callback to run before
// React commits the next render, as a synchronous invalidation would.
func directoryConfirmationVM(t *testing.T, kind string) *sobek.Runtime {
	t.Helper()
	vm := frontendDirectoryWorkspaceVM(t)
	dir, err := filepath.Abs("../../web/src/components/inventory")
	if err != nil {
		t.Fatal(err)
	}
	entry := map[string]string{"remove": "removal.jsx", "upload": "manualUpload.jsx"}[kind]
	built := api.Build(api.BuildOptions{
		EntryPoints: []string{filepath.Join(dir, entry)}, Bundle: true, Write: false, Format: api.FormatIIFE,
		GlobalName: "Confirmation", Platform: api.PlatformNeutral,
		External: []string{"react", "lucide-react", "*.css", "./common.jsx", "../ui.jsx"},
	})
	if len(built.Errors) != 0 || len(built.OutputFiles) != 1 {
		t.Fatalf("credential confirmation bundle: %v", built.Errors)
	}
	if err := vm.Set("kind", kind); err != nil {
		t.Fatal(err)
	}
	frontendPollingRun(t, vm, string(built.OutputFiles[0].Contents))
	frontendPollingRun(t, vm, directoryWorkspaceFixture+`
var crypto={randomUUID:()=>"synthetic-confirmation"};
var AbortController=class {
 constructor(){this.signal={aborted:false,addEventListener:(_,fn)=>this.signal.onabort=fn,removeEventListener:()=>{this.signal.onabort=null;}};}
 abort(){this.signal.aborted=true;this.signal.onabort?.();}
};
var dialogName=kind==="remove"?"InventoryRemovalDialog":"ManualUploadDialog";
function confirmation(){
 workspace=renderWorkspace();
 const props=find(workspace.dialogs,dialogName).props;
 hookCursor=128;
 const tree=Confirmation[dialogName](props);
 for(const run of layoutQueue.splice(0))run();
 for(const run of effectQueue.splice(0))run();
 const button=findButton(tree,kind==="remove"?"删除 1 条本地凭证":"上传 1 条凭证");
 return {tree,button,send:kind==="remove"?button?.props.onClick:find(tree,"form")?.props.onSubmit};
}
function posts(){return requests.filter(request=>request.options.method==="POST");}
workspace.toggle([two],true);workspace=renderWorkspace();
if(kind==="remove")workspace.openRemoval(null);else workspace.openUpload(null);
confirmation();
`)
	if kind == "upload" {
		frontendPollingRun(t, vm, `
assert(requests.length===1&&requests[0].url==="/api/inventory/targets/cpa?view=manual","expected the local target read only");
ok(requests[0],{running:false,policy:{revision:3},connection:{configured:true,baseUrl:"https://fixture.invalid",revision:"connection-1"}});
`)
	}
	frontendPollingRun(t, vm, `
confirmation();var retained=confirmation(),event={preventDefault(){}};
assert(retained.button&&!retained.button.props.disabled&&!posts().length,"fixture did not start with a usable confirmation");
`)
	return vm
}

func TestFrontendAccountDirectoryCredentialDialogRechecksScopeAtSubmit(t *testing.T) {
	for _, kind := range []string{"remove", "upload"} {
		for _, change := range []string{"same", "unrelated", "other-action", "unverified", "absent", "revision", "generation", "authorization", "workspace", "user", "ineligible", "other-target", "cpa-disabled"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				vm := directoryConfirmationVM(t, kind)
				if err := vm.Set("change", change); err != nil {
					t.Fatal(err)
				}
				frontendPollingRun(t, vm, `
var allowed=["same","unrelated","other-action","other-target"].includes(change)||(kind==="remove"&&change==="cpa-disabled");
var updated=cloneDirectory(two),other=cloneDirectory(one);
if(change==="unverified")workspaceOptions.list.fresh=false;
else{
 if(change==="unrelated")other.revision++;
 if(change==="revision")updated.revision++;
 if(change==="generation")updated.generation++;
 if(change==="authorization")updated.authorizationRevision="replacement";
 if(change==="workspace")updated.workspace="workspace-two";
 if(change==="user")updated.userId="another-user";
 if(change==="ineligible")updated.actions[kind]=false;
 if(change==="other-action")updated.actions[kind==="upload"?"remove":"upload"]=false;
 if(change==="cpa-disabled")updated.compatible=["sub2api"];
 if(change==="other-target")updated.compatible=["cpa"];
 const selection=change==="absent"?[other]:[other,updated];
 workspaceOptions.list={...workspaceOptions.list,data:{items:[other],selection,total:selection.length}};
 confirmation();
}
retained.send(event);retained.send(event);
assert(posts().length===(allowed?1:0),"old confirmation sent a write after "+change+" or blocked an unrelated change");
if(!allowed){
 const next=confirmation();
 assert(next.button?.props.disabled,"stale action still looks available");
 next.send(event);
 assert(!posts().length&&workspace.pendingUploads[uploadReceipt.id]===uploadReceipt&&recovery.removals[removalReceipt.id]===removalReceipt,"invalid confirmation dispatched or cleared a prior receipt");
 if(change==="unverified"){
  workspaceOptions.list={...workspaceOptions.list,fresh:true};
  const restored=confirmation();
  assert(!restored.button.props.disabled&&!posts().length,"same verified selection did not recover, or automatically replayed");
  restored.send(event);assert(posts().length===1,"fresh confirmation could not submit");
 }
}
if(posts().length){
 const sent=JSON.parse(posts()[0].options.body).ids;
 assert(sent.length===1&&sent[0].id===two.id&&sent[0].revision===1&&sent[0].expectedState==="available","confirmation retargeted a different object");
}
unmount();
`)
			})
		}
	}
}

func TestFrontendAccountDirectoryCredentialDialogDiscardsObsoleteConfirmation(t *testing.T) {
	for _, kind := range []string{"remove", "upload"} {
		t.Run(kind+"/stop", func(t *testing.T) {
			vm := directoryConfirmationVM(t, kind)
			frontendPollingRun(t, vm, `
retained.send(event);assert(posts().length===1,"initial write missing");
const stop=findButton(confirmation().tree,"结束等待");
assert(stop,"submitted request did not enter waiting");stop.props.onClick();
const waiting=confirmation();
assert(findButton(waiting.tree,kind==="remove"?"核对删除结果":"核对上传回执"),"stopped request lost verification");
retained.send(event);
assert(posts().length===1,"a previous click submitted again after waiting ended");
unmount();
`)
		})
	}
	t.Run("upload/switch", func(t *testing.T) {
		vm := directoryConfirmationVM(t, "upload")
		frontendPollingRun(t, vm, `
find(retained.tree,"select").props.onChange({target:{value:"sub2api"}});
const pending=confirmation();assert(pending.button.props.disabled,"new destination used the old configuration");
retained.send(event);assert(!posts().length,"old destination callback sent after the user switched targets");
unmount();
`)
	})
}

func TestFrontendAccountDirectoryMixedScopeChecksAccountBeforeChoosingType(t *testing.T) {
	for _, action := range []string{"上传", "删除", "重登授权"} {
		t.Run(action, func(t *testing.T) {
			vm := frontendDirectoryAppVM(t)
			if err := vm.Set("action", action); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, accountDirectoryMixedAppFixture+`
findButton(mixedTree,action).props.onClick();mixedTree=render();
const choice={"上传":"上传账号（1 条）","删除":"移入回收站（1 条）","重登授权":"继续处理账号（1 条）"}[action];
const retained=findButton(mixedScope(mixedTree),choice);
const replacement={...mixedAccount.account,email:"other@example.invalid"};
accountPollingProps.setJobs([replacement]);accountPollingProps.setJobSelectionIndex([replacement]);mixedTree=render();
assert(findButton(mixedScope(mixedTree),choice)?.props.disabled,"same ID with changed identity can still be confirmed");
retained.props.onClick();mixedTree=render();
assert(mixedScope(mixedTree)&&!find(mixedTree,"ManualUploadDialog")&&!find(mixedTree,"ReloginActionDialog")&&!requests.length,"changed identity entered old mixed confirmation");
if(action!=="重登授权"){
 const credentialChoice=findButton(mixedScope(mixedTree),action==="上传"?"上传纯凭证（1 条）":"删除本地凭证（1 条）");
 assert(!credentialChoice.props.disabled,"new account identity incorrectly blocked the unchanged credential");
 inventoryWorkspace.openUpload=inventoryWorkspace.openRemoval=(_,items)=>mixedInventoryCalls.push(items);
 credentialChoice.props.onClick();render();
 assert(mixedInventoryCalls.length===1&&mixedInventoryCalls[0][0].id===mixedCredential.credential.id&&!requests.length,"unchanged credential did not reach its own action");
}
`)
		})
	}
}

func TestFrontendAccountDirectoryRetainedUploadBindsOnlyChosenConnection(t *testing.T) {
	for _, route := range []string{"manual", "relogin", "totp"} {
		for _, target := range []string{"cpa", "sub2api"} {
			t.Run(route+"/"+target, func(t *testing.T) {
				vm := frontendInsightsVM(t, "hooks/accountCommands.js")
				if err := vm.Set("route", route); err != nil {
					t.Fatal(err)
				}
				if err := vm.Set("target", target); err != nil {
					t.Fatal(err)
				}
				frontendPollingRun(t, vm, `
{
const account={id:"selected",accountVersion:"seen-selected",email:"selected@example.invalid",createdAt:"2026-12-18T09:27:28Z",lastOperationAt:"2026-12-19T10:27:28Z",status:"completed",authorizationMethod:"chatgpt",canDownload:true,canForceRelogin:true,canSetupTotp:true};
const available={available:true,configured:true,ready:true};
const original={baseUrl:"https://original.example.invalid",groupIds:[1]};
const replacement={baseUrl:"https://replacement.example.invalid",groupIds:[2]};
const props={token:"test",accounts:{jobs:[account],jobSelectionIndex:[account],selectedJobIds:new Set([account.id]),refresh(){ }},
 features:{cpaUpload:true,sub2apiUpload:true,reloginAutoUpload:true,forceRelogin:true,totpSetup:true},
 settings:{proxy:{commandOptions:{}},uploadTarget:target,selectUploadTarget:()=>true,uploadTargets:{sub2api:available,cpa:available},
 sub2api:{settings:original,protection:{snapshot:{revision:1},isReady:()=>true}},cpa:{configured:true,settings:{revision:1}}},feedback:{showNotice(){},setError(){}},headingRef:{current:null},trash:{},navigation:{}};
function renderCommand(){hookCursor=0;const value=Insights.useAccountCommands(props);for(const run of effectQueue.splice(0))run();return value}
const commands=renderCommand();
if(route==="manual")commands.requestManualUpload([account.id]);
else if(route==="relogin")commands.forceReloginAccount(account);else commands.setupTotpAccount(account,false,false);
const prior=renderCommand();
const options={uploadTarget:target,uploadAfterRelogin:true,uploadAfterTotp:true,reloginAfterTotp:true};
function send(command){return (route==="manual"?command.submitManualUpload():route==="relogin"?command.submitReloginAction(options):command.submitTotpAction(options))?.catch(()=>{});}
props.settings={...props.settings,[target]:target==="cpa"?{configured:true,settings:{revision:2}}:{settings:replacement,protection:{snapshot:{revision:2},isReady:()=>true}}};
const next=renderCommand();
send(prior);assert(!requests.length,"retained confirmation silently adopted a replacement "+target+" connection");
// Changes to the *other* destination do not invalidate this confirmation.
props.settings={...props.settings,...(target==="cpa"?{sub2api:{settings:replacement}}:{cpa:{configured:true,settings:{revision:2}}})};
renderCommand();send(next);
assert(requests.length===1,"unchanged chosen target was blocked after the other target changed");
const {body,headers}=requests[0].options;
if(target==="cpa")assert(headers["X-CPA-Revision"]==="2"&&!body.includes("original.example.invalid")&&!body.includes("replacement.example.invalid")&&!Object.hasOwn(JSON.parse(body),"sub2apiConfig")&&!Object.hasOwn(JSON.parse(body),"config"),"CPA command mixed target data");
else assert(headers["X-Sub2API-Revision"]==="2"&&!Object.hasOwn(headers,"X-CPA-Revision")&&body.includes("replacement.example.invalid"),"Sub2API request inherited a CPA header or wrong address");
unmount();
}
`)
			})
		}
	}
}

func TestFrontendAccountDirectoryAccountDialogBindsIdentity(t *testing.T) {
	for _, kind := range []string{"download", "upload"} {
		for _, change := range []string{"email", "createdAt", "attempt", "lastOperationAt", "canDownload", "metadata", "other"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				vm := frontendInsightsVM(t, "hooks/accountCommands.js")
				if err := vm.Set("kind", kind); err != nil {
					t.Fatal(err)
				}
				if err := vm.Set("change", change); err != nil {
					t.Fatal(err)
				}
				frontendPollingRun(t, vm, `
var rows=["first","second","other"].map(id=>({id,accountVersion:"seen-"+id,email:id+"@example.invalid",status:"completed",createdAt:"2026-12-20T12:00:00Z",attempt:1,lastOperationAt:"2026-12-21T12:00:00Z",authorizationMethod:"chatgpt",canDownload:true}));
var selected=new Set(["first","second"]);
var accountProps={token:"session-A",accounts:{jobs:[rows[0]],jobSelectionIndex:rows,selectedJobIds:selected,refresh:{verified:true}},
 features:{cpaUpload:true,sub2apiUpload:true},settings:{uploadTarget:"sub2api",selectUploadTarget:()=>true,uploadTargets:{sub2api:{available:true,ready:true}},sub2api:{settings:{},protection:{snapshot:{revision:1},isReady:()=>true}}},
 feedback:{showNotice(){},setError(){}},headingRef:{current:null},trash:{},navigation:{}};
function renderCommand(){
 hookCursor=0;const value=Insights.useAccountCommands(accountProps);
 for(const run of effectQueue.splice(0))run();return value;
}
var commands=renderCommand();
if(kind==="upload")commands.requestManualUpload([...selected]);else commands.requestDownload();
var prior=renderCommand();
assert((kind==="upload"?prior.manualUploadAction:prior.downloadAction)?.ids.join()==="first,second","fixture did not capture cross-page account selection");
var patch={email:{email:"replacement@example.invalid"},createdAt:{createdAt:"2026-12-22T12:00:00Z"},attempt:{attempt:2},lastOperationAt:{lastOperationAt:"2026-12-23T00:00:00Z"},canDownload:{canDownload:false},metadata:{manualExpiresAt:"2026-12-31T12:00:00Z"},other:{attempt:2}}[change];
accountProps.accounts.jobSelectionIndex=rows.map((row,i)=>i===(change==="other"?2:1)?{...row,...patch}:row);
commands=renderCommand();
function send(command){if(kind==="upload")command.submitManualUpload();else command.submitDownload("sub2api");}
send(prior);send(commands);
var allowed=change==="metadata"||change==="other";
assert(requests.length===(allowed?1:0),"account confirmation ignored changed "+change+" or blocked unrelated metadata");
if(!allowed){
 assert(kind==="upload"?commands.manualUploadProblem(prior.manualUploadAction.ids,"sub2api"):!commands.downloadJobs.length,"stale account confirmation still shows an available action");
 assert(selected.size===2,"denial discarded the selection");
}
unmount();
`)
			})
		}
	}
}
