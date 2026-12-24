// Real frame clock and the complete production App/Go API. The only configured
// remote services are loopback sentinels, and browsing must never call them.
import "../src/main.jsx";

const one = selector => document.querySelector(selector);
const frame = () => new Promise(resolve => requestAnimationFrame(resolve));
const elapsed = start => Math.round((performance.now() - start) * 1000);
const targetGroup = () => one('[role="radiogroup"][aria-label="目标服务"]');
const targetRadio = target => targetGroup()?.querySelector('input[type="radio"][name="pool-monitor-target"][value="' + target + '"]');

// Observe the committed DOM independently from the next animation frame. A
// fixed polling delay would swamp short local reads and hide a second request.
function until(ready) {
  return new Promise((resolve, reject) => {
    const observer = new MutationObserver(check);
    const timer = setTimeout(() => { observer.disconnect(); reject(new Error("timeout")); }, 5000);
    function check() {
      const value = ready();
      if (!value) return;
      observer.disconnect();
      clearTimeout(timer);
      resolve(value);
    }
    observer.observe(document.getElementById("root"), {
      subtree: true, childList: true, characterData: true, attributes: true,
    });
    check();
  });
}

function loaded(target) {
  const picker = targetGroup()?.querySelector('input[type="radio"][name="pool-monitor-target"]:checked');
  const saved = one('[aria-label="统一监控策略"][data-target="' + target + '"][data-fresh="true"]');
  const sub = target === "sub2api";
  return picker?.value === target && !picker.matches(":disabled") && !picker.closest("[inert]") &&
    saved?.querySelector('[name="targetCount"]')?.value === (sub ? "22" : "11") && picker;
}

let phase = 1;
async function run() {
  await until(() => targetGroup()?.querySelectorAll('input[type="radio"][name="pool-monitor-target"]').length === 2);
  if (one('select[aria-label="监控模式"]') || one('select[aria-label="目标服务"]')) throw new Error("obsolete monitor selector");
  phase = 2;
  let picker = await until(() => loaded("cpa"));
  await frame();
  if (!(await fetch("/begin", {method:"POST"})).ok) throw new Error("setup");
  await frame();
  const domUS = [], frameUS = [];
  for (let i = 0; i < 20; i++) {
    phase = 10 + i;
    const target = i % 2 ? "cpa" : "sub2api";
    const next = targetRadio(target);
    if (!next || next.matches(":disabled") || next.closest("[inert]")) throw new Error("target unavailable");
    next.focus();
    const start = performance.now();
    next.click();
    picker = await until(() => loaded(target));
    domUS.push(elapsed(start));
    await frame();
    frameUS.push(elapsed(start));
    if (loaded(target) !== picker || !picker.getClientRects().length ||
        !one('[aria-label="统一监控策略"] [name="targetCount"]').getClientRects().length) throw new Error("layout");
  }
  await frame();
  return {domUS, frameUS};
}

run().catch(error => ({failed:phase,error:error.message})).then(result =>
  fetch("/capture", {method:"POST", body:JSON.stringify(result)}));
