package console

import (
	"testing"

	"github.com/grafana/sobek"
)

func frontendInventoryImportScopeVM(t *testing.T) *sobek.Runtime {
	t.Helper()
	vm := frontendDirectoryPresentationVM(t, "components/inventory/import.jsx", "ImportScope")
	frontendPollingRun(t, vm, `
// Each explicit component instance owns its hooks. In particular, an old
// setter cannot mutate the hook slots of a replacement import pane.
var importFrame=null, importFrames=[], importReaders=[], importHostAllowed=true, importOperation=0;
function newImportFrame(){const frame={slots:[],effects:[],mounted:true};importFrames.push(frame);return frame;}
React.useState=initial=>{
 const slots=hookSlots,id=hookCursor++,owner=importFrame;
 if(!slots[id]){
  const slot={value:typeof initial==="function"?initial():initial};
  slot.set=value=>{if(owner.mounted)slot.value=typeof value==="function"?value(slot.value):value;};
  slots[id]=slot;
 }
 return [slots[id].value,slots[id].set];
};
React.useEffect=(run,deps)=>{
 const slots=hookSlots,id=hookCursor++,owner=importFrame,previous=slots[id];
 if(!previous||deps.some((value,index)=>!Object.is(value,previous.deps[index]))){
  const slot={deps,cleanup:previous?.cleanup};slots[id]=slot;
  owner.effects.push(()=>{if(owner.mounted){slot.cleanup?.();slot.cleanup=run();}});
 }
};
React.useLayoutEffect=React.useEffect;
function renderImportFrame(frame,render){
 assert(frame.mounted,"rendered an unmounted component instance");
 const previousSlots=hookSlots,previousCursor=hookCursor,previousFrame=importFrame;
 hookSlots=frame.slots;hookCursor=0;importFrame=frame;
 try{const tree=render();for(const effect of frame.effects.splice(0))effect();return tree;}
 finally{hookSlots=previousSlots;hookCursor=previousCursor;importFrame=previousFrame;}
}
function unmountImportFrame(frame){
 if(!frame.mounted)return;
 frame.mounted=false;for(const slot of frame.slots)slot?.cleanup?.();frame.effects=[];
}
// Mock browser I/O only: production parsing, preview counting, action
// admission, multipart construction and receipt validation stay bundled.
var FileReader=class {
 readAsArrayBuffer(file){this.file=file;this.readyState=1;importReaders.push(this);}
 complete(){assert(this.readyState===1,"preview read already ended");this.result=this.file.contents;this.readyState=2;this.onload?.();}
 abort(){this.readyState=2;this.aborted=true;}
};
FileReader.LOADING=1;
var TextDecoder=class {decode(value){return value;}};
var FormData=class {
 constructor(){this.entries=[];}
 append(key,value){this.entries.push([key,value]);}
 get(key){return this.entries.find(entry=>entry[0]===key)?.[1]??null;}
 getAll(key){return this.entries.filter(entry=>entry[0]===key).map(entry=>entry[1]);}
};
var crypto={randomUUID:()=>"synthetic-import-"+(++importOperation)};
function importFile(name){const contents=JSON.stringify({type:"codex",email:name+"@example.invalid"});return {name:name+".json",type:"application/json",size:contents.length,contents};}
function importEvent(){return {preventDefault(){},stopPropagation(){}};}
function importDrop(file){return {...importEvent(),type:"drop",dataTransfer:{types:["Files"],files:[file],dropEffect:"copy"}};}
function mountImportPane(options={}){
 const pane={frame:newImportFrame(),picker:newImportFrame(),pendingEvents:[],receipts:[],activity:[],closes:0};
 pane.props={token:"session-A",embedded:true,active:true,canAct:()=>importHostAllowed,
  onPending(value){pane.pendingEvents.push(value);pane.props.pending=value;},
  onReceipt(value,imported){pane.receipts.push({value,imported});},
  onActivity(value){pane.activity.push(value);},onClose(){pane.closes++;},...options};
 return pane;
}
function renderImportPane(pane,patch={}){
 pane.props={...pane.props,...patch};
 return renderImportFrame(pane.frame,()=>ImportScope.ImportDialog(pane.props));
}
function importPicker(pane,tree=renderImportPane(pane)){
 const node=findMatching(tree,value=>typeof value.type==="function"&&value.type.name==="FilePicker");
 assert(node,"editable import file picker missing");
 const picker=renderImportFrame(pane.picker,()=>node.type(node.props));
 return {node,input:findMatching(picker,value=>value.type==="input"&&value.props.type==="file")};
}
function addImportFile(pane,file){
 const input=importPicker(pane).input;
 const target={files:[file],value:"synthetic-selected-file"};input.props.onChange({target});
 assert(target.value==="","file input did not allow choosing the same file again");
 renderImportPane(pane);
 const reader=importReaders.at(-1);assert(reader?.file===file,"actual importer did not start its preview");
 reader.complete();return renderImportPane(pane);
}
function openImportLookup(pane,id){
 findButton(renderImportPane(pane),"核对导入批次").props.onClick();
 let tree=renderImportPane(pane);
 const form=findMatching(tree,node=>node.type==="form"&&node.props.id==="inventory-import-lookup-form");
 find(form,"input").props.onChange({target:{value:id}});
 tree=renderImportPane(pane);
 return findMatching(tree,node=>node.type==="form"&&node.props.id==="inventory-import-lookup-form");
}
function retainImportCallbacks(pane){
 const tree=renderImportPane(pane),picker=importPicker(pane,tree);
 const submit=findButton(tree,"导入 1 个账号");assert(submit&&!submit.props.disabled,"preview did not enable the actual submit action");
 return {submit:submit.props.onClick,file:picker.input.props.onChange,remove:picker.node.props.onRemove,
  drop:tree.props.onDrop,close:findButton(tree,"关闭").props.onClick,selection:picker.node.props.selection};
}
function completeImportReceipt(id){return {id,status:"complete",results:[{id:"a".repeat(64),fileIndex:1,itemIndex:1,status:"saved",code:"SAVED_AVAILABLE"}]};}
function unmountImportPane(pane){unmountImportFrame(pane.picker);unmountImportFrame(pane.frame);}
function cleanupImportPanes(){
 for(const frame of importFrames)unmountImportFrame(frame);
 assert(timers.size===0&&[...events.values()].every(listeners=>listeners.size===0),"import component leaked timers or event listeners");
}
`)
	return vm
}

func TestFrontendInventoryImportScopePreservesQueueAndRejectsUnavailableCallbacks(t *testing.T) {
	for _, denial := range []string{"hidden", "host-blocked"} {
		t.Run(denial, func(t *testing.T) {
			vm := frontendInventoryImportScopeVM(t)
			if err := vm.Set("importDenial", denial); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
var pane=mountImportPane(),originalFile=importFile("original"),unownedFile=importFile("unowned");
addImportFile(pane,originalFile);
var retained=retainImportCallbacks(pane),originalSelection=retained.selection;
assert(originalSelection.items.length===1&&originalSelection.items[0].preview.entries===1,"production preview did not count the queued account");
if(importDenial==="hidden")assert(renderImportPane(pane,{active:false}).props.hidden,"credential pane was not hidden");
else importHostAllowed=false; // Host permission can change before another React render.
retained.file({target:{files:[unownedFile],value:"new-file"}});
retained.remove(originalSelection.items[0].key);
var drop=importDrop(unownedFile);retained.drop(drop);retained.submit(importEvent());retained.close();
assert(drop.dataTransfer.dropEffect==="none","unavailable pane accepted a file drop");
assert(requests.length===0&&pane.pendingEvents.length===0&&pane.closes===0,"unavailable callback started a request, replaced recovery or closed the host");
importHostAllowed=true;
var restored=renderImportPane(pane,{active:true}),picker=importPicker(pane,restored);
assert(picker.node.props.selection===originalSelection&&picker.node.props.selection.items[0].file===originalFile,"format/permission switch lost or changed the original file queue");
assert(picker.node.props.summary.accounts===1&&!picker.node.props.summary.pending,"returning pane discarded its completed file preview");
findButton(restored,"导入 1 个账号").props.onClick(importEvent());
assert(requests.length===1&&requests[0].options.method==="POST"&&requests[0].url==="/api/inventory/imports","restored pane could not admit one explicit import");
assert(requests[0].options.body.getAll("files").length===1&&requests[0].options.body.get("files")===originalFile,"blocked file callbacks contaminated the multipart request");
assert(pane.pendingEvents.length===1&&pane.pendingEvents[0].count===1&&pane.pendingEvents[0].entries[0]===1,"admitted import lost original file coverage");
cleanupImportPanes();
`)
		})
	}
}

func TestFrontendInventoryImportScopePreservesLookupAndRecoveryIdentity(t *testing.T) {
	for _, source := range []string{"draft", "pending"} {
		for _, denial := range []string{"hidden", "host-blocked"} {
			t.Run(source+"/"+denial, func(t *testing.T) {
				vm := frontendInventoryImportScopeVM(t)
				for name, value := range map[string]string{"importLookupSource": source, "importDenial": denial} {
					if err := vm.Set(name, value); err != nil {
						t.Fatal(err)
					}
				}
				frontendPollingRun(t, vm, `
var originalPending={id:"original-batch",count:1,entries:[1]};
var pane=mountImportPane(importLookupSource==="pending"?{pending:originalPending}:{}),verify,input;
if(importLookupSource==="draft"){
 const form=openImportLookup(pane,"original-batch");verify=form.props.onSubmit;input=find(form,"input").props.onChange;
}else verify=findButton(renderImportPane(pane),"读取批次回执").props.onClick;
if(importDenial==="hidden")renderImportPane(pane,{active:false});else importHostAllowed=false;
input?.({target:{value:"wrong-batch"}});verify(importEvent());verify(importEvent());
assert(requests.length===0&&pane.pendingEvents.length===0,"unavailable lookup queried or changed its original recovery marker");
importHostAllowed=true;
var tree=renderImportPane(pane,{active:true});
if(importLookupSource==="draft"){
 const form=findMatching(tree,node=>node.type==="form"&&node.props.id==="inventory-import-lookup-form");
 assert(find(form,"input").props.value==="original-batch","hidden/blocked input callback replaced the lookup draft");
 assert(!findMatching(tree,node=>node.props?.className==="inventory-import-lookup").props.hidden,"same-scope lookup disclosure was lost");
 form.props.onSubmit(importEvent());form.props.onSubmit(importEvent());
}else{
 assert(pane.props.pending===originalPending&&content(tree).includes("original-batch"),"same-scope switch replaced the pending operation identity");
 findButton(tree,"读取批次回执").props.onClick(importEvent());verify(importEvent());
}
assert(requests.length===1&&requests[0].options.method==="GET"&&requests[0].url==="/api/inventory/imports/original-batch","restored lookup did not read exactly the original batch once");
ok(requests[0],completeImportReceipt("original-batch"));
`)
				frontendPollingRun(t, vm, `
assert(pane.receipts.length===1&&pane.receipts[0].value.id==="original-batch","original lookup receipt was not delivered");
assert(pane.receipts[0].imported===(importLookupSource==="pending"),"historical lookup was confused with a locally admitted import");
assert(pane.pendingEvents.length===1&&pane.pendingEvents[0]===null&&requests.length===1,"lookup completion replayed a write or retained false recovery evidence");
cleanupImportPanes();
`)
			})
		}
	}
}

func TestFrontendInventoryImportScopeSettlesAdmittedWriteWhileHidden(t *testing.T) {
	vm := frontendInventoryImportScopeVM(t)
	frontendPollingRun(t, vm, `
var pane=mountImportPane(),originalFile=importFile("admitted");
addImportFile(pane,originalFile);
var retained=retainImportCallbacks(pane);retained.submit(importEvent());retained.submit(importEvent());
assert(requests.length===1&&pane.pendingEvents.length===1,"rapid original submission admitted more than one write");
var originalRequest=requests[0],originalPending=pane.pendingEvents[0],originalID=originalRequest.options.body.get("operationId");
assert(originalPending.id===originalID&&originalPending.entries[0]===1,"recovery ID/coverage did not match the actual multipart submission");
var waiting=renderImportPane(pane),stopWaiting=findButton(waiting,"结束等待").props.onClick;
importHostAllowed=false;
var hidden=renderImportPane(pane,{active:false});
retained.submit(importEvent());retained.file({target:{files:[importFile("late")],value:"late"}});stopWaiting();
assert(hidden.props.hidden&&hidden.props["data-stage"]==="saving"&&pane.activity.at(-1)===true,"hiding the pane canceled its admitted write or cleared busy state");
assert(requests.length===1&&pane.props.pending===originalPending&&!originalRequest.options.signal,"hidden pane replayed/canceled the write or replaced recovery evidence");
ok(originalRequest,completeImportReceipt(originalID));
`)
	frontendPollingRun(t, vm, `
var hidden=renderImportPane(pane);
assert(hidden.props.hidden&&hidden.props["data-stage"]==="receipt","original receipt did not settle in the hidden pane");
assert(pane.receipts.length===1&&pane.receipts[0].value.id===originalID&&pane.receipts[0].imported,"hidden completion was lost or attributed to another batch");
assert(pane.pendingEvents.length===2&&pane.pendingEvents[0]===originalPending&&pane.pendingEvents[1]===null,"hidden completion did not clear exactly its original pending marker");
assert(pane.activity.join(",")==="true,false","hidden completion left the host busy or produced duplicate activity transitions");
retained.submit(importEvent());assert(requests.length===1,"hidden settled callback replayed the original write");
importHostAllowed=true;
var restored=renderImportPane(pane,{active:true});
// The bundler may rename the named function inside the memo assignment.
// Select the actual exported component and render its confirmed receipt.
var receipt=find(restored,ImportScope.BatchReceipt);
assert(restored.props["data-stage"]==="receipt"&&receipt?.props.batch===pane.receipts[0].value&&receipt.props.batch.id===originalID,"returning to the credential pane lost the original receipt");
var receiptTree=renderImportFrame(newImportFrame(),()=>receipt.type(receipt.props));
assert(content(receiptTree).includes(originalID)&&content(receiptTree).includes("已加入自动补充"),"restored receipt did not display its original batch and confirmed import result");
assert(requests.length===1&&findButton(restored,"继续导入"),"showing a completed pane replayed import or removed its next-batch action");
cleanupImportPanes();
`)
}

func TestFrontendInventoryImportScopeUnmountedCallbacksCannotBorrowReplacementAdmission(t *testing.T) {
	for _, replacement := range []string{"new-batch", "new-token", "token-return"} {
		t.Run(replacement, func(t *testing.T) {
			vm := frontendInventoryImportScopeVM(t)
			if err := vm.Set("importReplacement", replacement); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
function retainedUnmountedImport(token,name){
 const pane=mountImportPane({token}),form=openImportLookup(pane,name+"-lookup");
 const verify=form.props.onSubmit;
 addImportFile(pane,importFile(name));
 const callbacks={...retainImportCallbacks(pane),verify,pane};
 unmountImportPane(pane);return callbacks;
}
var obsolete=[retainedUnmountedImport("session-A","old")];
if(importReplacement==="token-return")obsolete.push(retainedUnmountedImport("session-B","middle"));
var currentToken=importReplacement==="new-token"?"session-B":"session-A";
var pane=mountImportPane({token:currentToken}),currentFile=importFile("replacement");
addImportFile(pane,currentFile);
var current=retainImportCallbacks(pane),currentSelection=current.selection;
// The generic host permission is true for the replacement. A detached
// pane must still fail the real action hook's ownership check, even when
// the token text returns to its original value.
assert(importHostAllowed,"replacement host was not authorized");
for(const old of obsolete){
 old.file({target:{files:[importFile("stale-addition")],value:"stale"}});
 old.remove(old.selection.items[0].key);old.drop(importDrop(importFile("stale-drop")));
 old.submit(importEvent());old.verify(importEvent());
}
assert(requests.length===0&&obsolete.every(old=>old.pane.pendingEvents.length===0&&old.pane.receipts.length===0),"unmounted callbacks borrowed the replacement host/token authorization");
var picker=importPicker(pane);
assert(picker.node.props.selection===currentSelection&&currentSelection.items.length===1&&currentSelection.items[0].file===currentFile,"old file callback polluted the new batch queue");
current.submit(importEvent());current.submit(importEvent());
assert(requests.length===1&&requests[0].options.headers["X-Console-Token"]===currentToken,"replacement did not admit exactly one write using its own token");
assert(requests[0].options.body.get("files")===currentFile&&pane.pendingEvents.length===1,"replacement write inherited old batch materials or recovery evidence");
cleanupImportPanes();
`)
		})
	}
}
