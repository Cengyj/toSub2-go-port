package console

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

func TestInventoryConditionalReadsVerifyCurrentRepresentation(t *testing.T) {
	s := localReadConsole(t, 26, 0)
	const token = "synthetic-token"
	call := func(path, auth string, tags ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.Host = "127.0.0.1"
		r.Header.Set("X-Console-Token", auth)
		r.Header.Set("X-Inventory-Validate", "1")
		for _, v := range tags {
			r.Header.Add("If-None-Match", v)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("private cache boundary lost")
		}
		return w
	}
	for _, path := range []string{historyReadPath, "/api/inventory/items", "/api/inventory/targets/sub2api", "/api/inventory/automatic-target", "/api/inventory/targets/sub2api?view=manual"} {
		full := frontendRequest(s, http.MethodGet, path, nil, token)
		first := call(path, token)
		tag := first.Header().Get("ETag")
		if full.Code != 200 || first.Code != 200 || len(tag) != 66 || full.Header().Get("ETag") != "" || !bytes.Equal(full.Body.Bytes(), first.Body.Bytes()) {
			t.Fatal("default read or representation changed", path)
		}
		again := call(path, token, tag)
		if again.Code != 304 || again.Body.Len() != 0 || again.Header().Get("ETag") != tag {
			t.Fatal("unchanged view was not revalidated", path, again.Code)
		}
		if call(path, "", tag).Code != 403 || call(path, token, tag, tag).Code != 200 || call(path, token, "*").Code != 200 {
			t.Fatal("accepted missing authorization or ambiguous validator", path)
		}
	}
	before := call(historyReadPath, token)
	tag := before.Header().Get("ETag")
	if call("/api/inventory/targets/sub2api", token, tag).Code != 200 {
		t.Fatal("validator crossed views")
	}
	run := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", "local-00000025.json")
	original, err := os.ReadFile(run)
	if err != nil {
		t.Fatal(err)
	}
	after := bytes.Replace(original, []byte("plan_ready"), []byte("plan_other"), 1)
	if bytes.Equal(original, after) || len(original) != len(after) {
		t.Fatal("invalid fixture")
	}
	if err := privatefile.Write(t.Context(), run, after); err != nil {
		t.Fatal(err)
	}
	changed := call(historyReadPath, token, tag)
	if changed.Code != 200 || !bytes.Contains(changed.Body.Bytes(), []byte("plan_other")) || changed.Header().Get("ETag") == tag {
		t.Fatal("same-length replacement hidden")
	}
	bad := filepath.Join(filepath.Dir(run), "local-00000000.json")
	if err := privatefile.Write(t.Context(), bad, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if res := call(historyReadPath, token, changed.Header().Get("ETag")); res.Code < 500 || res.Header().Get("ETag") != "" {
		t.Fatal("damaged off-page item confirmed previous state")
	}
}

func TestFrontendInventoryConditionalReadsStayInScope(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, `
const original={items:[],total:0}, tag='"'+'2'.repeat(64)+'"', other='"'+'3'.repeat(64)+'"';
const read=Browser.createInventoryReader("synthetic","items?page=1");
let calls=[], data, problem;
function run(reader,status,validator,cache,body,signal) {
  data=problem=null;
  globalThis.fetch=async (url,opts)=>{
    calls.push(opts.headers);
    return {ok:status===200,status,headers:{get:k=>k==="ETag"?validator:cache},json:async()=>body};
  };
  reader(signal).then(v=>data=v,err=>problem=err);
}
run(read,200,tag,"no-store",original);
`)
	frontendPollingRun(t, vm, `
assert(data===original&&!problem&&!calls[0]["If-None-Match"]&&calls[0]["X-Inventory-Validate"]==="1","bad initial read");
run(read,304,tag,"no-store");
`)
	frontendPollingRun(t, vm, `
assert(data===original&&!problem&&calls[1]["If-None-Match"]===tag,"304 lost the displayed object");
run(read,304,other,"no-store");
`)
	frontendPollingRun(t, vm, `
assert(!data&&problem&&!problem.uncertain,"wrong tag accepted");
run(read,304,tag,"public");
`)
	frontendPollingRun(t, vm, `
assert(!data&&problem,"shared response accepted");
run(read,304,tag,"public, x-no-store");
`)
	frontendPollingRun(t, vm, `
assert(!data&&problem,"invalid cache directive accepted");
run(Browser.createInventoryReader("other","items?page=1"),304,tag,"no-store");
`)
	frontendPollingRun(t, vm, `
assert(!data&&problem&&!calls.at(-1)["If-None-Match"],"first request borrowed another scope");
run(read,200,other,"no-store",{items:[2]},{aborted:true});
`)
	frontendPollingRun(t, vm, `
run(read,304,tag,"no-store");
`)
	frontendPollingRun(t, vm, `
assert(data===original&&!problem&&calls.at(-1)["If-None-Match"]===tag,"canceled request replaced view");
run(read,200,null,"no-store",{items:[4]});
`)
	frontendPollingRun(t, vm, `
assert(data?.items?.[0]===4,"older server failed");
run(read,304,tag,"no-store");
`)
	frontendPollingRun(t, vm, `
assert(!data&&problem&&!calls.at(-1)["If-None-Match"],"old response retained a stale tag");
`)
}

func TestFrontendInventoryPagesCheckRowsBeforeCaching(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, `
const stock = data => Browser.validInventoryPage(data,"items",1,25);
const item = {id:"a".repeat(64),revision:1,state:"pending"};
const page = {items:[item],total:1,page:1,pageSize:25,counts:{pending:2,paused:3}};
assert(stock(page),"filtered total must be independent of full inventory counts");
const peerItem = {...item,id:"b".repeat(64)};
const two = {...page,total:2,items:[item,peerItem]};
assert(stock(two) && !stock({...two,counts:{pending:1,paused:1}}),"page exceeded an individual state count");
assert(page.counts.pending===2 && stock(two),"validation modified the returned inventory counts");
assert(Browser.validInventoryPage({...page,page:2,items:[]},"items",2,25),"valid page after list shrank rejected");
for(const edit of [
  {items:null},{items:{}},{items:[null]},{items:[]},{total:-1},{total:2},{total:"1"},
  {page:2},{pageSize:10},{counts:[]},{counts:{}},{counts:{pending:1.5}},{counts:{pending:1,other:-1}},
  {items:[{...item,id:""}]},{items:[{...item,revision:0}]},{items:[item,item],total:2},
]) assert(!stock({...page,...edit}),"bad inventory payload accepted");
const run = {operationId:"same-operation",target:"cpa"};
const peer = {...run,target:"sub2api"};
const history = (items,target="") => Browser.validInventoryPage({items,total:items.length},"runs",1,15,target);
assert(history([run,peer]) && history([peer],"sub2api") && history([]),"run identity lost its target");
assert(!history([run,run]) && !history([run],"sub2api") && !history([null]) && !history([{}]),"wrong history association");
const read = Browser.createInventoryReader("synthetic","items?page=1&pageSize=25",stock);
const first = '"'+'1'.repeat(64)+'"', invalid = '"'+'2'.repeat(64)+'"';
let headers, data, error;
function receive(status, tag, body) {
  data=error=null;
  globalThis.fetch = async (_, options) => {
    headers=options.headers;
    return {ok:status===200,status,headers:{get:k=>k==="ETag"?tag:"no-store"},json:async()=>body};
  };
  read().then(v=>data=v,e=>error=e);
}
receive(200,first,page);
`)
	frontendPollingRun(t, vm, `
assert(!error && data===page,"initial page lost");
receive(200,invalid,{...page,total:2});
`)
	frontendPollingRun(t, vm, `
assert(!data && error && error.message.includes("待核实"),"partial page confirmed");
receive(304,first);
`)
	frontendPollingRun(t, vm, `
assert(headers["If-None-Match"]===first && !error && data===page,"bad page poisoned a subsequent 304");
`)
}

func TestFrontendInventoryConditionalInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-conditional.jsx")
	s := localReadConsole(t, 26, 0)
	handler := s.Handler()
	var calls atomic.Int32
	inventoryBrowserScenario(t, assets, 1280, "light", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != historyReadPath {
			t.Errorf("unexpected request %s", r.Method)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		call := calls.Add(1)
		if r.Header.Get("X-Inventory-Validate") != "1" || (call == 1 || call == 7) != (r.Header.Get("If-None-Match") == "") {
			t.Errorf("wrong validation scope at read %d", call)
		}
		if call == 4 {
			// Preserve the displayed snapshot on failure. The next 304
			// must still restore the view's freshness.
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "inventory_unavailable"})
			return
		}
		if call == 6 {
			path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", "local-00000025.json")
			b, err := os.ReadFile(path)
			if err != nil || privatefile.Write(r.Context(), path, bytes.Replace(b, []byte("plan_ready"), []byte("plan_other"), 1)) != nil {
				t.Error("failed to replace fixture")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	if calls.Load() != 7 {
		t.Fatalf("got %d history reads", calls.Load())
	}
}
