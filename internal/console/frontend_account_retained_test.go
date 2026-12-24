package console

import "testing"

func TestFrontendAccountPageSelectionChecksCurrentRowsAndSelection(t *testing.T) {
	for _, change := range []string{"created", "email", "page", "selection", "unverified", "other-session", "metadata", "operation", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			vm := frontendAppCommandVM(t)
			if err := vm.Set("change", change); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
prepareBatch();
appState.setSelectedJobIds(new Set());
const rows=appState.jobs;
const selection=tree=>findMatching(tree,node=>node.props?.["aria-label"]==="选择当前页全部记录");
const previous=render(), retained=selection(previous), retainedAll=findButton(previous,"本页全选");
const patch={created:{createdAt:"2026-12-10T00:00:00.000000001Z"},email:{email:"other@example.invalid"},
 operation:{lastOperationAt:"2026-12-15T00:00:00Z"},metadata:{manualExpiresAt:"2026-12-30T00:00:00Z"}}[change]||{};
const next=rows.map((row,i)=>i?row:{...row,...patch});
appState.setJobs(change==="page"?[next[1]]:next);appState.setJobSelectionIndex(next);
if(change==="page")appState.setPage(2);
if(change==="selection")appState.setSelectedJobIds(new Set(["skipped"]));
if(change==="other-session")appState.setToken("other-synthetic");
if(change==="unverified")appCommandListVerified=false;
render();
const current=["unchanged","metadata","operation"].includes(change);
retained.props.onChange(); render();
const expected=current?"queued,failed,skipped":change==="selection"?"skipped":"";
assert([...appState.selectedJobIds].join()===expected,"retained page selection transferred to other rows, session, or selection");
if(!current){
 retainedAll.props.onClick(); render();
 assert([...appState.selectedJobIds].join()===expected,"toolbar restored a stale page selection");
 appCommandListVerified=true;
 selection(render()).props.onChange();render();
 assert(appState.selectedJobIds.size===(change==="page"?1:3)&&appState.selectedJobIds.has("failed"),"current page could not be selected");
}
assert(!requests.length,"page selection dispatched a request");`)
		})
	}
}

func TestFrontendAccountDetailsCannotFollowReusedID(t *testing.T) {
	for _, dialog := range []string{"AccountInfoDialog", "AccountInsightsDialog", "AccountQualityDialog"} {
		for _, change := range []string{"created", "email", "metadata"} {
			t.Run(dialog+"/"+change, func(t *testing.T) {
				vm := frontendAppCommandVM(t)
				if err := vm.Set("testDialog", dialog); err != nil {
					t.Fatal(err)
				}
				if err := vm.Set("change", change); err != nil {
					t.Fatal(err)
				}
				frontendPollingRun(t, vm, `
prepareBatch();
appState.setFeatures({...appState.features,accountQuality:true,accountInsights:true,accountInfo:true});
const previous=find(render(),"JobRow").props;
const open={AccountInfoDialog:"onViewAccount",AccountInsightsDialog:"onViewInsights",AccountQualityDialog:"onViewQuality"}[testDialog];
previous[open]();
assert(!!find(render(),testDialog),"missing original dialog");
const patch={created:{createdAt:"2026-12-10T00:00:00.000000001Z"},email:{email:"other@example.invalid"},metadata:{manualExpiresAt:"2026-12-30T00:00:00Z"}}[change];
const next=appState.jobs.map((row,i)=>i?row:{...row,...patch});
appState.setJobs(next);appState.setJobSelectionIndex(next);
const updated=render(), dialog=find(updated,testDialog);
if(change==="metadata"){
 assert(!!dialog&&!dialog.props.recordChanged,"unrelated metadata invalidated the current dialog");
}else{
 if(testDialog==="AccountInfoDialog")assert(dialog?.props.recordChanged,"private editor did not lock the replaced account");
 else assert(!dialog,"observation dialog silently switched to another account");
 dialog?.props.onClose();
 previous[open]();
 const old=find(render(),testDialog);
 assert(!old||old.props.recordChanged,"retained row opened details for a new record");
 find(render(),"JobRow").props[open]();
 const fresh=find(render(),testDialog);
 assert(fresh&&!fresh.props.recordChanged&&(fresh.props.job||fresh.props.subject).createdAt===next[0].createdAt&&
   (fresh.props.job||fresh.props.subject).email===next[0].email,"current row did not reopen its own detail");
}
assert(!requests.length,"opening details submitted work");`)
			})
		}
	}
}

func TestFrontendCredentialPageSelectionUsesInventoryRules(t *testing.T) {
	vm := frontendDirectoryWorkspaceVM(t)
	frontendPollingRun(t, vm, directoryWorkspaceFixture+`
const samePick = Workspace.sameCredentialSelection;
assert(samePick(one,cloneDirectory(one))&&samePick(one,{...one,plan:"plus"}),"unchanged credential or display metadata invalidated a page action");
const patches=[{id:two.id},{email:"other@example.invalid"},{workspace:"other"},{userId:"other"},{generation:2},{revision:2},
 {authorizationRevision:"other"},{state:"paused"},{removalRequestedAt:"2026-12-24T01:00:00Z"},
 {scopedReferences:true},...["activate","upload","repeatUpload","remove"].map(key=>({actions:{...one.actions,[key]:!one.actions[key]}}))];
for (const patch of patches)assert(!samePick(one,{...one,...patch}),"stale credential page admitted a changed "+Object.keys(patch)[0]);
assert(requests.length===0&&workspace.selected.size===0,"selection comparison submitted or changed work");
unmount();`)
}
