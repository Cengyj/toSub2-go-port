package console

import (
	"net/http"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
)

// Run actual mixed-directory pages through the browser's projection and
// selection hook. The first credential is off-page and shares its ID and
// email with an account fixture. Only a checkbox may follow display edits.
func TestFrontendCredentialSelectionSeparatesMetadataAndOperation(t *testing.T) {
	s, item, _, _ := directoryFixture(t)
	t.Cleanup(s.Close)
	vm := frontendDirectoryWorkspaceVM(t)
	read := func(name, pageSize string) {
		t.Helper()
		w := frontendRequest(s, http.MethodGet, "/api/account-directory?page=1&pageSize="+pageSize, nil, s.token)
		if w.Code != http.StatusOK {
			t.Fatal("directory unavailable", w.Code)
		}
		if err := vm.Set(name, w.Body.String()); err != nil {
			t.Fatal(err)
		}
	}
	if err := vm.Set("rawID", item.ID); err != nil {
		t.Fatal(err)
	}
	read("before", "20")
	read("offPage", "1")
	expires := time.Date(2032, 1, 1, 1, 2, 3, 4, time.UTC)
	edited, err := s.inventory.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, &expires)
	if err != nil || edited.Revision != item.Revision+1 || edited.Generation != item.Generation || len(edited.History) != len(item.History) {
		t.Fatal("expiry changed operation evidence", err)
	}
	read("after", "1")
	original := inventory.Selection{ID: item.ID, Revision: item.Revision, ExpectedState: item.State}
	changes, err := s.inventory.Remove(t.Context(), []inventory.Selection{original})
	if err != nil || len(changes) != 1 || changes[0].Code != "REVISION_CONFLICT" {
		t.Fatal("old removal lost its original item revision", err)
	}
	// Two operation events return the same material to the same state.
	// A newer revision alone must not be interpreted as display metadata.
	for _, enabled := range []bool{false, true} {
		changes, err = s.inventory.Activate(t.Context(), []inventory.Selection{{ID: item.ID, Revision: edited.Revision}}, enabled)
		if err != nil || len(changes) != 1 || changes[0].Revision != edited.Revision+1 {
			t.Fatal("failed to change local queue state", err)
		}
		edited.Revision = changes[0].Revision
	}
	read("returned", "1")
	frontendPollingRun(t, vm, `
var recovery={},workspaceOptions={token:"session-A",active:true,recovery,preferredTarget:"cpa",list:{fresh:true,loading:false,error:"",reload:()=>{throw new Error("unexpected reload");},timeZone:"UTC"}};
function page(value) {
 const data=Insights.validateAccountDirectory(JSON.parse(value));
 assert(data.selection.some(row=>row.id==="account:"+rawID)&&data.selection.some(row=>row.id==="credential:"+rawID),"mixed identity missing");
 workspaceOptions.list={...workspaceOptions.list,data:{items:data.credentials,selection:data.credentialSelection,total:data.credentialSelection.length}};
 renderWorkspace();return renderWorkspace();
}
var workspace=page(before);
workspace.toggle(workspace.checkable,true);workspace=page(offPage);
assert(!workspaceOptions.list.data.items.some(item=>item.id===rawID)&&workspaceOptions.list.data.selection.length===2,"invalid off-page credential fixture");
assert(workspace.selected.size===2&&!workspace.batchDisabled&&workspace.canPause,"initial choices missing");
const oldPause=workspace.activate;
workspace.openRemoval(null);workspace=renderWorkspace();
const prior=find(workspace.dialogs,"InventoryRemovalDialog").props;
assert(!prior.confirmationProblem(),"original removal was not available");
workspace=page(after);
const pick=workspace.selected.get(rawID),next=workspaceOptions.list.data.selection.find(item=>item.id===rawID);
assert(workspace.selected.size===2&&pick&&pick.revision===next.revision&&workspace.changedSelections===0,"only manual expiry changed, yet the selected credential disappeared");
assert(prior.confirmationProblem()&&prior.selection.find(item=>item.id===rawID).revision===next.revision-1,"metadata silently rebased an open removal");
find(workspace.dialogs,"InventoryRemovalDialog").props.onClose();workspace=renderWorkspace();
oldPause(false);
assert(!requests.length,"stale button adopted a new CAS revision");
workspace.openRemoval(null);workspace=renderWorkspace();
const renewed=find(workspace.dialogs,"InventoryRemovalDialog").props;
assert(!renewed.confirmationProblem()&&renewed.selection.find(item=>item.id===rawID).revision===next.revision,"new confirmation did not bind the current revision");
workspace=page(returned);
const current=workspaceOptions.list.data.selection.find(item=>item.id===rawID);
assert(current.state===next.state&&current.generation===next.generation&&current.revision===next.revision+2,"operation fixture did not return to the original state");
assert(renewed.confirmationProblem()&&workspace.selected.size===1&&!workspace.selected.has(rawID)&&workspace.changedSelections===1,"intervening operation was mistaken for a metadata edit");
assert(!requests.length,"selection reconciliation triggered a request");unmount();
`)
}

func TestFrontendCredentialSelectionMetadataNeedsUnchangedEvidence(t *testing.T) {
	vm := frontendDirectoryWorkspaceVM(t)
	frontendPollingRun(t, vm, directoryWorkspaceFixture+`
const base={...one,revision:5,operationEvents:2};
function publish(item,offPage=false){
 workspaceOptions.list={...workspaceOptions.list,data:{items:offPage?[two]:[item],selection:[item,two],total:2}};
 renderWorkspace();workspace=renderWorkspace();
}
for(const [name,patch] of Object.entries({
 metadata:{},rollback:{revision:4},missing:{operationEvents:undefined},action:{operationEvents:4},
 generation:{generation:2},grant:{authorizationRevision:"another"},owner:{userId:"other"},workspace:{workspace:"other"},
 email:{email:"other@example.invalid"},imported:{importedAt:"2026-12-01T00:00:00Z"},
 target:{compatible:["cpa"]},state:{state:"paused"},removing:{removalRequestedAt:"2026-12-01T00:00:00Z"}
})){
 publish(base);
 workspace.toggle([base,two],true);workspace=renderWorkspace();
 const saved=workspace.selected.get(one.id);
 recovery.uploadSelection=new Map([[one.id,saved]]);
 publish({...base,revision:7,...patch},true);
 assert(workspace.selected.has(two.id)&&saved.revision===5,"changed unrelated choice or edited an existing receipt");
 if(name==="metadata"){
  assert(workspace.selected.get(one.id)?.revision===7&&workspace.changedSelections===0&&recovery.uploadSelection.get(one.id)?.revision===7,"two metadata edits caused a deselection");
 }else{
  assert(!workspace.selected.has(one.id)&&!recovery.uploadSelection.has(one.id)&&workspace.changedSelections===1,"unsafe automatic reselection after "+name);
 }
 assert(recovery.uploads[uploadReceipt.id]===uploadReceipt&&recovery.removals[removalReceipt.id]===removalReceipt&&workspace.unverified===activationReceipt,"lost a pending receipt");
 workspace.clearSelection();workspace=renderWorkspace();
}
publish(base);
workspace.toggle([base,two],true);workspace=renderWorkspace();
workspace.toggle([base],false);
publish({...base,revision:6},true);
assert(!workspace.selected.has(one.id)&&workspace.selected.has(two.id),"metadata poll reversed a user deselection");
for(const invalid of [0,null,-1,1.5,"2",Number.MAX_SAFE_INTEGER+1,"inconsistent"]){
 const data=directorySnapshot([directoryCredential(one.id,{operationEvents:invalid==="inconsistent"?2:invalid})]);
 if(invalid==="inconsistent")data.selection[0].credential.operationEvents=3;
 let rejected=false;
 try{Insights.validateAccountDirectory(data);}catch{rejected=true;}
 assert(rejected,"accepted inconsistent operation evidence "+invalid);
}
assert(!requests.length&&!reloads,"selection reconciliation performed work");
unmount();
`)
}
