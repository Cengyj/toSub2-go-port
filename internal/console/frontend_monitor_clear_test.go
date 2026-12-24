package console

import (
	"path/filepath"
	"testing"

	"github.com/evanw/esbuild/pkg/api"
)

func TestFrontendMonitorHistoryClearReceiptRequiresConfirmedScope(t *testing.T) {
	vm := frontendInsightsVM(t, "hooks/inventory.js")
	frontendPollingRun(t, vm, `
React.useLayoutEffect=(run,deps)=>React.useEffect(run,deps||[]);
Intl.DateTimeFormat=function(){return {resolvedOptions:()=>({timeZone:"UTC"}),format:v=>String(v)}};
Intl.NumberFormat=function(){return {format:v=>String(v)}};
var AbortSignal={};
confirmAccepted=true;
`)
	entry, err := filepath.Abs("../../web/src/components/inventory/runs.jsx")
	if err != nil {
		t.Fatal(err)
	}
	built := api.Build(api.BuildOptions{EntryPoints: []string{entry}, Bundle: true, Write: false, Format: api.FormatIIFE, GlobalName: "Ledger", Platform: api.PlatformNeutral,
		External: []string{"react", "lucide-react", "*.css", "*/ui.jsx"}})
	if len(built.Errors) != 0 || len(built.OutputFiles) != 1 {
		t.Fatal("history bundle failed", built.Errors)
	}
	frontendPollingRun(t, vm, string(built.OutputFiles[0].Contents))
	frontendPollingRun(t, vm, `
const renderHistory=()=>{
 hookCursor=0;
 const tree=Ledger.InventoryRuns({token:"synthetic",unified:true,fixedTarget:"cpa",allowAllTargets:true});
 for(const run of effectQueue.splice(0))run();
 return tree;
};
const button=tree=>findMatching(tree,node=>node.props?.["aria-label"]==="清空记录");
const readHistory=()=>{
 const req=requests.at(-1);
 assert(req.options.method==="GET"&&req.url.startsWith("/api/pool-monitor/runs?target=cpa"),"expected read-only history");
 ok(req,{total:1,items:[{target:"cpa",operationId:"current-activity",action:"preview",code:"plan_ready",at:"2026-12-20T00:00:00Z"}]});
};
renderHistory();
`)
	for _, tc := range []struct {
		body   string
		status int
		want   string
	}{
		{`{"target":"cpa","cleared":1,"retained":0,"uncertain":true}`, 200, "待核实"},
		{`{"target":"cpa","cleared":1,"retained":0,"outcome":"unknown"}`, 200, "待核实"},
		{`{"target":"cpa","cleared":1,"retained":0,"ok":false}`, 200, "待核实"},
		{`{"target":"cpa","cleared":1,"retained":0,"success":false}`, 200, "待核实"},
		{`{"target":"cpa","cleared":1,"retained":0,"error":"contradictory"}`, 200, "待核实"},
		{`{"target":"all","cleared":1,"retained":0}`, 200, "待核实"},
		{`{"code":"MAINTENANCE_ACTIVE","outcome":"not_accepted","uncertain":true}`, 503, "待核实"},
		{`{"code":"MAINTENANCE_ACTIVE","outcome":"not_accepted"}`, 503, "维护期间未清空记录"},
		{`{"target":"cpa","cleared":1,"retained":0}`, 200, "已清空 1 条"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			if err := vm.Set("responseBody", tc.body); err != nil {
				t.Fatal(err)
			}
			if err := vm.Set("responseStatus", tc.status); err != nil {
				t.Fatal(err)
			}
			if err := vm.Set("expectedFeedback", tc.want); err != nil {
				t.Fatal(err)
			}
			frontendPollingRun(t, vm, `readHistory();`)
			frontendPollingRun(t, vm, `{
 const clear=button(renderHistory());
 assert(!clear.props.disabled,"clear unavailable after verified GET");
 const event={currentTarget:{isConnected:true,disabled:false}};
 clear.props.onClick(event);clear.props.onClick(event);
}`)
			frontendPollingRun(t, vm, `{
 const req=requests.at(-1);
 assert(req.url==="/api/pool-monitor/runs/clear"&&req.options.method==="POST"&&req.options.body==='{"target":"cpa"}',"wrong scope");
 req.resolve({ok:responseStatus===200,status:responseStatus,json:async()=>JSON.parse(responseBody)});
}`)
			frontendPollingRun(t, vm, `{
 const tree=renderHistory();
 assert(content(tree).includes(expectedFeedback),"unverified or conflicting archive outcome "+responseBody);
 assert(button(tree).props.disabled,"clear usable before GET");
}`)
		})
	}
	frontendPollingRun(t, vm, `
assert(requests.length===19&&requests.filter(r=>r.options.method==="POST").length===9,"extra dispatch or missing readback");
unmount();
`)
}
