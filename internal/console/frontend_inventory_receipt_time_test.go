package console

import "testing"

func TestFrontendInventoryReceiptLocalTimes(t *testing.T) {
	vm := frontendBrowserVM(t, "inventory")
	frontendPollingRun(t, vm, `
const NativeDate = Date;
const local = (year, month, day, hour) => new NativeDate(year, month-1, day, hour).toISOString();
let now = local(2026,1,10,23), zone = "America/New_York", built = 0, formatted = 0;
globalThis.Date = class extends NativeDate {
  constructor(...args) { super(...(args.length ? args : [now])); }
};
Intl.DateTimeFormat = function(language, options) {
  assert(language === "zh-CN" && options.hour12 === false &&
    [options.hour,options.minute,options.second].every(v => v === "2-digit"), "clock format changed");
  const dated = options.day !== undefined;
  assert(options.month === options.day && (!dated || options.day === "2-digit"), "date format changed");
  // New York and Lima agree in January but not in July. Intl captures the
  // viewer zone when constructed, even when the current offset is unchanged.
  const viewer = zone;
  built++;
  return {format(date) {
    formatted++;
    const delta = viewer === "America/Lima" && date.getMonth() === 6 ? -1 : 0;
    return (dated ? "dated/" : "today/") + (date.getHours() + delta);
  }};
};
const winter = local(2026,1,10,8), summer = local(2026,7,10,12), prior = local(2025,1,10,9);
const render = Browser.createReceiptTimeText();
for (const missing of [undefined, null, "", 0, "0001-01-01T00:00:00Z"]) {
  assert(render(missing) === "—" && Browser.timeText(missing) === "—", "missing or zero timestamp");
}
assert(render("invalid") === "-" && Browser.timeText("invalid") === "-" && built === 0, "invalid time formatted");
assert([winter,winter,summer,summer,prior,winter].map(render).join() ===
  "today/8,today/8,dated/12,dated/12,dated/9,today/8", "wrong local day, month or year");
assert(built === 2 && formatted === 4, "extra formats or adjacent reformatting");
zone = "America/Lima";
assert([winter,summer].map(Browser.createReceiptTimeText()).join() === "today/8,dated/11", "previous zone retained");
now = local(2026,1,11,0);
assert([winter,summer].map(Browser.createReceiptTimeText()).join() === "dated/8,dated/11", "previous day retained");
assert(built === 5, "unused format was built or previous render was retained");
assert([winter,summer].map(Browser.timeText).join() === "dated/8,dated/11", "single-value path");
zone = "America/New_York";
assert(Browser.timeText(summer) === "dated/12", "single-value path retained another zone");
`)
}
