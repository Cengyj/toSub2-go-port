package console

import "testing"

func TestFrontendInventoryLocalTimes(t *testing.T) {
	vm := frontendAutoRepairComponentVM(t, "inventory/item")
	frontendPollingRun(t, vm, `
const RealDate = Date;
const local = (day, hour) => new RealDate(2026, 0, day, hour, 0, 0).getTime();
let clock = local(10,12), shift = 0, formats = 0, exactFormats = 0;
globalThis.Date = class extends RealDate {
  constructor(...values) { super((values.length ? new RealDate(...values).getTime() : clock) + shift); }
};
Intl.DateTimeFormat = function(language, options) {
  if (options.dateStyle) {
    assert(language === "zh-CN", "wrong exact date language");
    exactFormats++;
    return {format: () => options.dateStyle + "/" + (options.timeZone || "local")};
  }
  assert(language === "zh-CN" && options.hour12 === false, "inventory time format changed");
  formats++;
  return {format: date => (options.day ? "other-day" : "today") + "/" + date.getHours()};
};
const imported = new RealDate(local(10,8)).toISOString();
function label(value, expected, source) {
  hookCursor=0;
  const row=RepairUI.InventoryTime({value,source});
  const time=find(row,"time");
  assert(time?.props.dateTime===value && time.props.title && content(time)===expected, "wrong local label: "+expected);
  assert(content(row).includes("核实时间")===(source==="confirmation"), "source marker stale");
}
label(imported,"today/8");
const first=formats;
for(let i=0;i<10;i++) label(imported,"today/8",i%2 ? "confirmation" : undefined);
const repeated=formats-first;
clock=local(11,12);
label(imported,"other-day/8");
shift=3600000;
label(imported,"other-day/9");
label(new RealDate(local(11,10)).toISOString(),"today/11");
for(const value of ["0001-01-01T00:00:00Z","invalid",undefined]) {
  hookCursor=0;
  assert(content(RepairUI.InventoryTime({value}))==="—", "invalid inventory timestamp was formatted");
}
assert(first===1 && repeated===0,"rebuilt "+repeated+" date formatters across 10 unrelated renders");
assert(exactFormats===2,"exact date formatters were not shared");
const beforeFull = formats;
for (const timeZone of ["America/New_York","America/Lima","America/Lima"]) {
  hookCursor=0;
  const time=find(RepairUI.InventoryTime({value:imported,full:true,timeZone}),"time");
  assert(time?.props.title==="medium/"+timeZone && content(time)==="short/"+timeZone,"stale viewer zone");
}
assert(exactFormats===6 && formats===beforeFull,"full labels built unused or repeated formatters");
`)
}

func TestFrontendInventoryFreshnessInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-freshness.jsx")
	t.Run("desktop", func(t *testing.T) {
		inventoryBrowserScenario(t, assets, 1280, "light", nil)
	})
	t.Run("narrow", func(t *testing.T) {
		inventoryBrowserScenario(t, assets, 320, "dark", nil)
	})
}
