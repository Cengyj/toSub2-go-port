package console

import "testing"

// Keep the two time labels current across a new job snapshot, a local day
// boundary and a zone change. A selection-only render needs no new formatter.
func TestFrontendAccountRowLocalTimes(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "accounts")
	frontendPollingRun(t, vm, frontendAccountOperationTreeQueries)
	frontendPollingRun(t, vm, `
const RealDate = Date;
const local = (day, hour) => new RealDate(2026, 0, day, hour, 0, 0).getTime();
let clock = local(10,12), shift = 0, formats = 0;
// Shift the observed local clock without changing the server's timestamp.
globalThis.Date = class extends RealDate {
  constructor(...values) { super((values.length ? new RealDate(...values).getTime() : clock) + shift); }
};
Intl.DateTimeFormat = function(language, options) {
  assert(language === "zh-CN" && options.hour12 === false, "local time format changed");
  formats++;
  return {format: date => (options.day ? "other-day" : "today") + "/" + date.getHours()};
};
const job = {id:"time-row",email:"time-row@example.test",authorizationMethod:"chatgpt",
  status:"imported",createdAt:new RealDate(local(10,8)).toISOString(),lastOperationAt:new RealDate(local(10,9)).toISOString()};
function labels(snapshot, selected, expected) {
  hookCursor=0;
  const row=RepairUI.JobRow({job:snapshot,token:"synthetic",selected,selectionSupported:true});
  const times=operationElements(row,"time");
  assert(times.length===2 && times[0].props.dateTime===snapshot.createdAt && times[1].props.dateTime===(snapshot.lastOperationAt||snapshot.createdAt), "machine-readable timestamp changed");
  assert(times.map(content).join(",")===expected, "wrong local label: "+expected);
  assert(operationElements(row,"input")[0].props.checked===selected, "row no longer follows selection");
}
labels(job,false,"today/8,today/9");
const first=formats;
for(let i=0;i<10;i++) labels({...job},i%2===0,"today/8,today/9");
const repeated=formats-first;
clock=local(11,12);
labels(job,true,"other-day/8,other-day/9");
shift=3600000;
labels(job,false,"other-day/9,other-day/10");
labels({...job,lastOperationAt:new RealDate(local(11,10)).toISOString()},true,"other-day/9,today/11");
labels({...job,lastOperationAt:""},true,"other-day/9,other-day/9");
labels({...job,createdAt:"invalid",lastOperationAt:""},false,"-,-");
assert(requests.length===0, "displaying labels started a request");
assert(first===2 && repeated===0,"selection rebuilt "+repeated+" date formatters across 10 renders");
`)
}
