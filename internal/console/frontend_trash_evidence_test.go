package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"tosub2-go-port/internal/jobs"
)

func TestFrontendTrashReceiptUsesCommittedCount(t *testing.T) {
	s, _, _ := trashConsole(t)
	vm := frontendInsightsVM(t, "hooks/accountTrash.js")
	for _, tc := range []struct {
		key, action string
		confirmed   bool
	}{
		{"moved", "move", false}, {"restored", "restore", false}, {"purged", "purge", true},
	} {
		t.Run(tc.action, func(t *testing.T) {
			w := httptest.NewRecorder()
			// Move and restore replace the entire group together. Purge counts
			// only earlier groups whose final deletion already committed.
			s.writeTrashOutcome(w, tc.key, 1, []string{"first"}, jobs.ErrTrashUncertain, tc.key == "purged")
			if w.Code != http.StatusServiceUnavailable {
				t.Fatal("uncertain persistence returned success")
			}
			if err := vm.Set("reply", w.Body.String()); err != nil {
				t.Fatal(err)
			}
			if err := vm.Set("action", tc.action); err != nil {
				t.Fatal(err)
			}
			if err := vm.Set("confirmed", tc.confirmed); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `
var selected=["first","second"], entries=selected.map(id=>({id,recordCount:1,jobs:[{id}]}));
var receipt=Insights.describeTrashReceipt(action,JSON.parse(reply),new Error("unconfirmed"),selected,entries);
assert(receipt.outcome==="unknown"&&receipt.tone==="warning"&&receipt.message.includes("核对"),"unknown persistence became success");
assert(receipt.message.includes("已确认")===confirmed,"unconfirmed group was counted as durable or an earlier confirmed purge was hidden");
assert(receipt.affectedIds.length===(confirmed?1:0),"unknown visibility changed confirmed row identities");
`)
		})
	}
}

func TestFrontendTrashReceiptChecksTransportAndConfirmedGroups(t *testing.T) {
	for _, tc := range []struct {
		name, action, ids, reply, outcome string
		status, count                     int
	}{
		{"http-error", "move", "['one']", `{moved:1,affectedIds:['one'],outcome:'completed'}`, "unknown", 503, 0},
		{"maintenance", "move", "['one']", `{outcome:'not_accepted',code:'MAINTENANCE_ACTIVE',error:'维护中'}`, "not_accepted", 503, 0},
		{"maintenance-unknown", "move", "['one']", `{outcome:'not_accepted',code:'MAINTENANCE_ACTIVE',uncertain:true}`, "unknown", 503, 0},
		{"maintenance-positive", "move", "['one']", `{outcome:'not_accepted',moved:1,affectedIds:['one']}`, "unknown", 503, 0},
		{"maintenance-ok", "move", "['one']", `{outcome:'not_accepted',ok:true}`, "unknown", 503, 0},
		{"gate-timeout", "restore", "['a']", `{outcome:'failed',error:'等待回收站操作结束超时，本次请求尚未执行'}`, "failed", 503, 0},
		{"failed-with-history", "restore", "['a']", `{outcome:'failed',affectedIds:['one']}`, "unknown", 409, 0},
		{"error-on-success", "move", "['one']", `{moved:1,affectedIds:['one'],outcome:'completed',error:'failed'}`, "unknown", 200, 0},
		{"null-ok", "move", "['one']", `{moved:1,affectedIds:['one'],outcome:'completed',ok:null}`, "unknown", 200, 0},
		{"wrong-legacy-count", "move", "['one']", `{moved:1,deleted:0,affectedIds:['one'],outcome:'completed'}`, "unknown", 200, 0},
		{"string-ok", "restore", "['b']", `{restored:1,affectedIds:['two'],outcome:'completed',ok:'false'}`, "unknown", 200, 0},
		{"wrong-action", "restore", "['b']", `{restored:1,purged:1,affectedIds:['two'],outcome:'completed'}`, "unknown", 200, 0},
		{"null-pending", "purge", "['b']", `{purged:1,affectedIds:['two'],outcome:'completed',purgePending:null}`, "unknown", 200, 0},
		{"explicit-success", "purge", "['b']", `{purged:1,affectedIds:['two'],outcome:'completed',ok:true,purgePending:false,uncertain:false}`, "completed", 200, 1},
		{"no-groups", "move", "['one']", `{moved:0,affectedIds:[],outcome:'completed'}`, "unknown", 200, 0},
		{"move-over-count", "move", "['one']", `{moved:2,affectedIds:['one','old'],outcome:'completed'}`, "unknown", 200, 0},
		{"move-wrong-id", "move", "['one']", `{moved:1,affectedIds:['other'],outcome:'completed'}`, "unknown", 200, 0},
		{"move-histories", "move", "['one']", `{moved:1,affectedIds:['one','old','older'],outcome:'completed'}`, "completed", 200, 1},
		{"move-two-representatives", "move", "['one','old']", `{moved:1,affectedIds:['one','old','older'],outcome:'completed'}`, "unknown", 200, 0},
		{"restore-wrong-group", "restore", "['a']", `{restored:1,affectedIds:['two'],outcome:'completed'}`, "unknown", 200, 0},
		{"restore-incomplete", "restore", "['a','b']", `{restored:1,affectedIds:['one','old'],outcome:'completed'}`, "unknown", 200, 0},
		{"restore-partial", "restore", "['a','b']", `{restored:1,affectedIds:['one','old'],outcome:'partial'}`, "unknown", 409, 0},
		{"restore-failed-with-count", "restore", "['a']", `{restored:1,affectedIds:['one','old'],outcome:'failed'}`, "unknown", 409, 0},
		{"restore-duplicate", "restore", "['b']", `{restored:1,affectedIds:['two','two'],outcome:'completed'}`, "unknown", 200, 0},
		{"restore-history", "restore", "['a']", `{restored:1,affectedIds:['old','one'],outcome:'completed'}`, "completed", 200, 1},
		{"purge-foreign-member", "purge", "['a']", `{purged:1,affectedIds:['one','old','two'],outcome:'completed'}`, "unknown", 200, 0},
		{"purge-missing-history", "purge", "['a']", `{purged:1,affectedIds:['one'],outcome:'completed'}`, "unknown", 200, 0},
		{"purge-pending-completed", "purge", "['a']", `{purged:1,affectedIds:['one','old'],outcome:'completed',purgePending:true}`, "unknown", 200, 0},
		{"purge-pending-all", "purge", "['a']", `{purged:1,affectedIds:['one','old'],outcome:'partial',purgePending:true}`, "unknown", 409, 0},
		{"purge-partial-all", "purge", "['a']", `{purged:1,affectedIds:['one','old'],outcome:'partial'}`, "unknown", 409, 0},
		{"purge-unknown-all", "purge", "['a']", `{purged:1,affectedIds:['one','old'],outcome:'unknown',uncertain:true}`, "unknown", 503, 0},
		{"purge-pending-refused", "purge", "['a']", `{purged:0,affectedIds:[],outcome:'failed',purgePending:true}`, "unknown", 409, 0},
		{"purge-no-progress", "purge", "['a']", `{purged:0,affectedIds:[],outcome:'partial'}`, "unknown", 409, 0},
		{"purge-pending-move", "move", "['one']", `{moved:0,affectedIds:[],outcome:'partial',purgePending:true}`, "unknown", 409, 0},
		{"purge-over-count", "purge", "['a']", `{purged:2,affectedIds:['one','old'],outcome:'partial'}`, "unknown", 409, 0},
		{"purge-partial", "purge", "['a','b']", `{purged:1,affectedIds:['old','one'],outcome:'partial',purgePending:true}`, "partial", 409, 1},
		{"purge-skipped-first", "purge", "['a','b']", `{purged:1,affectedIds:['two'],outcome:'partial',purgePending:true}`, "unknown", 409, 0},
		{"purge-skipped-first-unknown", "purge", "['a','b']", `{purged:1,affectedIds:['two'],outcome:'unknown',uncertain:true,purgePending:true}`, "unknown", 503, 0},
		{"purge-reverse", "purge", "['b','a']", `{purged:1,affectedIds:['two'],outcome:'partial',purgePending:true}`, "partial", 409, 1},
		{"purge-reverse-unknown", "purge", "['b','a']", `{purged:1,affectedIds:['two'],outcome:'unknown',uncertain:true,purgePending:true}`, "unknown", 503, 1},
		{"purge-unconfirmed", "purge", "['a','b']", `{purged:1,affectedIds:['old','one'],outcome:'unknown',purgePending:true,uncertain:true}`, "unknown", 503, 1},
		{"purge-pending", "purge", "['a']", `{purged:0,affectedIds:[],outcome:'partial',purgePending:true}`, "partial", 409, 0},
		{"purge-complete", "purge", "['a','b']", `{purged:2,affectedIds:['two','one','old'],outcome:'completed'}`, "completed", 200, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountTrash.js")
			pending := tc.name == "purge-pending" || tc.action == "purge" && tc.count > 0 && tc.outcome != "completed"
			if err := vm.Set("expected", map[string]any{"status": tc.status, "count": tc.count, "outcome": tc.outcome, "pending": pending}); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendTrashHarness+`var hook=renderTrash();ok(requests[0],trashSettings);`)
			frontendPollingRun(t, vm, `hook=renderTrash();hook.reloadList();ok(requests[1],trashList([{...trashEntry("a"),recordCount:2,jobs:[{id:"one"},{id:"old"}]},{...trashEntry("b"),jobs:[{id:"two"}]}]));`)
			frontendPollingRun(t, vm, `
hook=renderTrash();const action="`+tc.action+`", ids=`+tc.ids+`, reply=`+tc.reply+`;
hook.mutate(action,ids,action==="move"?trashIdentities(...ids):undefined);requests[2].resolve({ok:expected.status===200,status:expected.status,json:async()=>reply});
`)
			frontendPollingRun(t, vm, `
hook=renderTrash();const receipt=receipts[0];assert(receipt.outcome===expected.outcome&&receipt.count===expected.count,"receipt contradicted HTTP status or the confirmed group scope");
assert(receipt.message.includes("未受理")===(expected.outcome==="not_accepted"),"contradictory receipt claimed no admission or maintenance refusal was hidden");
assert((receipt.tone==="success")===(expected.outcome==="completed")&&(receipt.affectedIds.length>0)===(expected.count>0),"unverified identities used for optimistic removal or valid history hidden");
if(reply.purgePending===true){
 assert(receipt.purgePending===expected.pending,"invalid receipt announced an irreversible change");
 assert(!receipt.message.includes("暂不可恢复"),"permanent cleanup incorrectly described as temporary");
 if(expected.pending)assert(receipt.message.includes("不可恢复"),"missing irreversible cleanup warning");
 if(expected.outcome==="unknown")assert(!receipt.message.includes("已标记为清理中"),"unconfirmed state was announced as committed");
}
if(action==="move"&&expected.count)assert(receipt.affectedIds.join()===ids.join(),"unselected historical ids optimistically removed before an authoritative list read");
assert(hook.verificationRequired&&requests[3].url==="/api/account-trash","mutation was not reconciled");
hook.mutate(action,ids,action==="move"?trashIdentities(...ids):undefined);assert(requests.filter(r=>r.options.method==="POST").length===1,"pending readback replayed mutation");unmount();
`)
		})
	}
}

func TestFrontendTrashCheckedMoveCountsDirectoryRepresentatives(t *testing.T) {
	s, m, _ := trashConsole(t)
	submitTrashIdentityFixture(t, m, "first-old", "first@example.test")
	first := submitTrashIdentityFixture(t, m, "first-representative", "First@example.test")
	second := submitTrashIdentityFixture(t, m, "second", "second@example.test")
	body := accountInsightJSON(t, map[string]any{
		"ids":      []string{first.ID, second.ID},
		"accounts": []any{trashIdentityFixture(second), trashIdentityFixture(first)},
	})
	w := trashRequest(s, http.MethodPost, "/api/account-trash/move", body)
	if w.Code != http.StatusOK || len(m.ListTrash()) != 2 {
		t.Fatal("checked move did not commit both groups")
	}
	for _, tc := range []struct {
		name, change, outcome, affected string
		status                          int
	}{
		{"two groups with three histories", "", "completed", "first-representative,second", 200},
		{"underreported groups", "moved:1", "unknown", "", 200},
		{"partial group contradicts atomic move", "outcome:'partial',moved:1,affectedIds:['first-old','first-representative']", "unknown", "", 409},
		{"partial with two representatives", "outcome:'partial',moved:1", "unknown", "", 409},
		{"retired deleted alias", "deleted:2", "unknown", "", 200},
		{"unconfirmed replacement", "outcome:'unknown',uncertain:true", "unknown", "", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := frontendInsightsVM(t, "hooks/accountTrash.js")
			if err := vm.Set("sample", map[string]any{
				"selection": string(body), "reply": w.Body.String(), "status": tc.status, "outcome": tc.outcome, "affected": tc.affected,
			}); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, frontendTrashHarness+`var hook=renderTrash();ok(requests[0],trashSettings);`)
			frontendPollingRun(t, vm, `
hook=renderTrash();
const {ids,accounts}=JSON.parse(sample.selection), original=JSON.parse(sample.reply);
assert(original.moved===2 && !Object.hasOwn(original,"deleted") && original.affectedIds.length===3,"invalid server fixture");
hook.mutate("move",ids,accounts);
assert(JSON.parse(requests[1].options.body).accounts.length===2,"lost checked move identities");
requests[1].resolve({ok:sample.status===200,status:sample.status,json:async()=>({...original,`+tc.change+`})});
`)
			frontendPollingRun(t, vm, `
hook=renderTrash();
const receipt=receipts[0];
assert(receipt.outcome===sample.outcome&&receipt.affectedIds.join()===sample.affected,"receipt confirmed the wrong groups");
assert(receipt.count===receipt.affectedIds.length&&(receipt.tone==="success")===(sample.outcome==="completed"),"incorrect confirmed count or tone");
hook.mutate("move",ids,accounts);
assert(hook.verificationRequired&&requests.length===3&&requests[2].url==="/api/account-trash"&&!requests[2].options.method,"verification repeated the move");
ok(requests[2],trashList());
`)
			frontendPollingRun(t, vm, `
hook=renderTrash();assert(!hook.verificationRequired&&requests.length===3,"fresh list did not release verification or replayed a write");unmount();
`)
		})
	}
}

func TestFrontendTrashRejectsIncompleteGroupAuthority(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountTrash.js")
	frontendPollingRun(t, vm, frontendTrashHarness+`
const first=trashEntry("a"), other=trashEntry("b");
for(const invalid of [[{...first,recordCount:2}],[{...first,recordCount:0,jobs:[]}],[{...first,recordCount:2,jobs:[{id:"one"},{id:"one"}]}],[first,other]]){
  let rejected=false;try{Insights.validateTrashList(trashList(invalid));}catch{rejected=true}
  assert(rejected,"an incomplete or duplicate job history was accepted as authoritative");
}
const valid=Insights.validateTrashList(trashList([first,{...other,jobs:[{id:"two"}]}]));assert(valid.entries.length===2,"distinct groups were rejected");
`)
}

func TestTrashHTTPPartialPurgeKeepsIndividualOutcomes(t *testing.T) {
	s, manager, _ := trashConsole(t)
	var ids []string
	for _, id := range []string{"first", "second", "third"} {
		if _, err := manager.Submit(jobs.Spec{ID: id, Email: id + "@example.invalid", ImportOnly: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.TrashAccounts(t.Context(), []string{id}); err != nil {
			t.Fatal(err)
		}
		for _, entry := range manager.ListTrash() {
			if entry.Jobs[0].ID == id {
				ids = append(ids, entry.ID)
			}
		}
	}
	var calls []string
	manager.SetTrashPurgeHook(func(_ context.Context, entry *jobs.TrashEntry) error {
		calls = append(calls, entry.Jobs[0].ID)
		if entry.ID == ids[1] {
			return jobs.ErrTrashQualityCleanup
		}
		return nil
	})
	w := trashRequest(s, http.MethodPost, "/api/account-trash/purge", accountInsightJSON(t, map[string]any{"ids": ids, "confirmPermanent": true}))
	var got struct {
		Outcome      string   `json:"outcome"`
		Purged       int      `json:"purged"`
		AffectedIDs  []string `json:"affectedIds"`
		PurgePending bool     `json:"purgePending"`
	}
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Outcome != "partial" ||
		got.Purged != 1 || len(got.AffectedIDs) != 1 || got.AffectedIDs[0] != "first" || !got.PurgePending ||
		len(calls) != 2 || calls[0] != "first" || calls[1] != "second" {
		t.Fatal("partial receipt lost committed, failed or skipped group")
	}
	if _, ok := manager.GetTrash(ids[0]); ok {
		t.Fatal("committed purge was still listed")
	}
	for i, id := range ids[1:] {
		entry, ok := manager.GetTrash(id)
		if !ok || entry.State != jobs.TrashStatePurging || (entry.LastError != "") != (i == 0) {
			t.Fatal("remaining groups should be irreversible with an error only on the failed one")
		}
	}
	vm := frontendInsightsVM(t, "hooks/accountTrash.js")
	if err := vm.Set("reply", w.Body.String()); err != nil {
		t.Fatal(err)
	}
	frontendPollingRun(t, vm, `
const selected=["first","second","third"], entries=selected.map(id=>({id,recordCount:1,jobs:[{id}]}));
const receipt=Insights.describeTrashReceipt("purge",JSON.parse(reply),new Error("partial"),selected,entries);
assert(receipt.outcome==="partial"&&receipt.affectedIds.join()==="first"&&receipt.message.includes("已确认彻底删除 1 个账号")&&receipt.message.includes("不可恢复"),"partial purge presented an incorrect scope");
`)
}

func TestFrontendTrashPauseRequiresServerEvidence(t *testing.T) {
	t.Run("settings", func(t *testing.T) {
		vm := frontendInsightsVM(t, "components/account-trash.jsx")
		frontendPollingRun(t, vm, `
var trash={settings:{schemaVersion:1,revision:2,retentionDays:7},retentionDraft:"0",uncertain:true,dirty:true};
var tree=renderComponent("AccountTrashSettings",{trash});
assert(!content(tree).includes("清理暂停")&&content(tree).includes("核实"),"a lost response cannot prove cleanup stopped");
assert(findButton(tree,"保存保留策略").props.disabled&&!findButton(tree,"重新读取配置").props.disabled,"unsafe or inaccessible verification");
trash.persistenceUnconfirmed=true;trash.settings.persistenceWarning="合成持久性警告";tree=renderComponent("AccountTrashSettings",{trash});
assert(content(tree).includes("自动清理暂停")&&!content(tree).includes("可能仍会执行")&&findButton(tree,"重新确认保存").props.disabled,"explicit server pause must be visible while a readback is still required");
unmount();
`)
	})
	t.Run("records", func(t *testing.T) {
		vm := frontendInsightsVM(t, "components/trash-records.jsx")
		frontendPollingRun(t, vm, frontendTrashRefinementHarness)
		frontendPollingRun(t, vm, `
pageTrash.uncertain=true;
var tree=renderRefinementPage(),label=content(tree);
assert(!label.includes("清理已暂停")&&!label.includes("清理暂停")&&label.includes("核实"),"unconfirmed settings claimed a pause in the list or row");
pageTrash.persistenceUnconfirmed=true;pageTrash.settings.persistenceWarning="合成持久性警告";
tree=renderRefinementPage();assert(content(tree).includes("自动清理已暂停")&&content(refinementRows(tree)[0]).includes("自动清理暂停"),"explicit pause evidence was lost");
pageTrash.saving=true;tree=renderRefinementPage();assert(findButton(refinementRows(tree)[0],"恢复").props.disabled&&findButton(refinementRows(tree)[0],"彻底删除").props.disabled&&content(tree).includes("保存"),"policy save left blocked actions enabled without an explanation");
pageTrash.saving=false;tree=renderRefinementPage();assert(!findButton(refinementRows(tree)[0],"恢复").props.disabled,"unverified retention settings incorrectly blocked an unrelated restore");
unmount();
`)
	})
}

func TestFrontendTrashPauseCannotOutliveTheAcknowledgedWrite(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/accountTrash.js")
	frontendPollingRun(t, vm, frontendTrashHarness+`var hook=renderTrash();ok(requests[0],trashSettings);`)
	frontendPollingRun(t, vm, `
hook=renderTrash();hook.setRetentionDraft("7");hook=renderTrash();hook.saveSettings();
var paused={...trashSettings,revision:2,retentionDays:7,persistenceWarning:"合成持久性警告"};
requests[1].resolve({ok:false,status:503,json:async()=>({settings:paused,outcome:"unknown",uncertain:true,error:"synthetic sync error"})});
`)
	frontendPollingRun(t, vm, `
hook=renderTrash();assert(hook.uncertain&&hook.persistenceUnconfirmed&&hook.settings.persistenceWarning,"server's explicit pause was hidden on error");ok(requests[2],trashList([],paused));
`)
	frontendPollingRun(t, vm, `hook=renderTrash();hook.reloadSettings();ok(requests[3],paused);`)
	frontendPollingRun(t, vm, `hook=renderTrash();hook.saveSettings();requests[4].reject(new Error("synthetic lost receipt"));`)
	frontendPollingRun(t, vm, `
hook=renderTrash();assert(hook.uncertain&&!hook.persistenceUnconfirmed&&!hook.settings.persistenceWarning,"previous pause was reused after a lost save response");
ok(requests[5],trashList([],paused));
`)
	frontendPollingRun(t, vm, `hook=renderTrash();assert(hook.uncertain&&hook.persistenceUnconfirmed&&hook.settings.persistenceWarning,"new evidence did not restore the pause or unexpectedly unlocked save");unmount();`)
}
