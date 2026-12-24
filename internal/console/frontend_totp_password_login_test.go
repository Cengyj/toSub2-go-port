package console

import "testing"

func TestFrontendTOTPActionsDoNotSubmitPasswordToggle(t *testing.T) {
	for _, entry := range []string{"reset", "setup", "explicit-off", "bps", "no-relogin", "without-password", "batch-one", "batch-off-page", "batch-many", "local"} {
		t.Run(entry, func(t *testing.T) {
			// Rows and off-page selection evidence are explicitly verified in
			// this request-shape fixture; admission and submission stay real.
			vm := frontendAppCommandVM(t)
			if err := vm.Set("entry", entry); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
prepareBatch();
const local=entry==="local",multiple=entry==="batch-many",offPage=entry==="batch-off-page",withoutPassword=entry==="without-password";
const index={id:"totp-login",email:"totp@synthetic.invalid",status:"canceled",operationStatus:"canceled",authorizationMethod:entry==="bps"?"bps":"chatgpt",canSetupTotp:true,canResetTotp:true,canCompleteTotp:local};
const row={...index,loginMode:withoutPassword?"email_otp":"password"},other={...row,id:"other",email:"other@synthetic.invalid"};
if(offPage)index.loginMode=row.loginMode;
appState.setJobs(offPage?[other]:[row]);appState.setJobSelectionIndex(multiple||offPage?[index,other]:[index]);
appState.setSelectedJobIds(new Set(multiple?[index.id,other.id]:[index.id]));
const tree=render();
if(entry.startsWith("batch"))findButton(tree,"重置 2FA").props.onClick();
else find(tree,"JobRow").props.onSetupTotp(entry!=="setup",local);
const dialog=find(render(),"TotpActionDialog");
assert(dialog&&requests.length===0,"TOTP confirmation submitted early");
assert(!("passwordLogin" in dialog.props.action),"TOTP dialog still exposed a password choice");
dialog.props.onSubmit({reloginAfterTotp:entry!=="no-relogin",authorizationMethod:entry==="bps"?"bps":"chatgpt",requirePasswordLogin:entry!=="explicit-off"});
assert(requests.length===1,"TOTP confirmation did not submit exactly once");
const request=requests[0],body=JSON.parse(request.options.body);
if(local)assert(request.url.endsWith("/complete-2fa")&&request.options.body==="{}","local completion gained a remote login option");
else{
 assert(request.url.endsWith(entry.startsWith("batch")?"/setup-2fa-batch":"/setup-2fa"),"TOTP used the authorization route");
 assert(!("requirePasswordLogin" in body),"TOTP sent a password toggle");
 if(entry==="bps")assert(body.authorizationMethod==="bps","later BPS authorization disabled the initial password login");
 if(entry==="no-relogin")assert(!("authorizationMethod" in body),"initial password login incorrectly required later authorization");
 assert(!("password" in body)&&!("totpSecret" in body)&&!("email_otp" in body),"TOTP option sent credential material");
}
`)
		})
	}
}

func TestFrontendLoginDialogsHaveNoPasswordToggle(t *testing.T) {
	for _, component := range []string{"accounts", "relogin-action-dialog"} {
		for _, mode := range []string{"reset", "setup", "bps", "batch", "local"} {
			t.Run(component+"/"+mode, func(t *testing.T) {
				vm := frontendAutoRepairComponentVM(t, component)
				vm.Set("componentName", component)
				vm.Set("mode", mode)
				frontendPollingRun(t, vm, `
storage.set("tosub2.totp-workflow-preferences-v1",JSON.stringify({reloginAfterTotp:mode==="bps",uploadAfterTotp:false}));
hookSlots=[];hookCursor=0;var submitted=[];
// A stale prop from an already-open page must not recreate the removed toggle.
const props={action:{passwordLogin:true,completeTotp:mode==="local",lockedMethod:mode==="local",resetTotp:mode!=="setup",batch:mode==="batch",eligibleCount:2,authorizationMethod:mode==="bps"?"bps":"chatgpt"},reloginAvailable:true,logoutAvailable:true,onSubmit:async value=>submitted.push(value),onClose(){}};
const tree=componentName==="accounts"?RepairUI.TotpActionDialog(props):RepairUI.ReloginActionDialog(props);
assert(!findMatching(tree,node=>node.props?.title==="密码登录"||node.props?.["aria-label"]==="密码登录"),"dialog still contains a password toggle");
assert(!content(tree).includes("密码登录仅对本次生效"),"dialog describes a removed option");
find(tree,"form").props.onSubmit({preventDefault(){}});
assert(submitted.length===1&&requests.length===0,"dialog made an unsolicited network call");
const body=submitted[0];
assert(!("requirePasswordLogin" in body),"dialog submitted the removed password option");
if(mode==="bps")assert(body.authorizationMethod==="bps","default password flow changed the selected provider");
if(mode==="local"&&componentName==="accounts")assert(JSON.stringify(body)==="{}","local save submitted workflow options");
`)
			})
		}
	}
}
