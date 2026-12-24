// Real frame clock, production App and a loopback-only synthetic HTTP server.
import "../src/main.jsx";

const one = selector => document.querySelector(selector);
const frame = () => new Promise(resolve => requestAnimationFrame(resolve));
const elapsed = start => Math.round((performance.now() - start) * 1000);
const select = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value").set;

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
  const picker = one('select[aria-label="管理目标"]');
  const saved = one('[aria-label="已保存的补充策略"]');
  const sub = target === "sub2api";
  return picker?.value === target && !picker.disabled && !picker.closest("[inert]") &&
    saved?.querySelector("h3")?.textContent.includes(sub ? "Sub2API" : "CPA") &&
    saved.querySelector(".policy-rule strong")?.textContent === (sub ? "22" : "11") && picker;
}

let phase = 1;
async function run() {
  const tab = await until(() => one(".stock-empty-drop") && one("#inventory-tab-policies"));
  tab.click();
  phase = 2;
  let picker = await until(() => loaded("cpa"));
  await frame();
  if (!(await fetch("/begin", {method:"POST"})).ok) throw new Error("setup");
  await frame();
  const domUS = [], frameUS = [];
  for (let i = 0; i < 20; i++) {
    phase = 10 + i;
    const target = i % 2 ? "cpa" : "sub2api";
    picker.focus();
    const start = performance.now();
    select.call(picker, target);
    picker.dispatchEvent(new Event("change", {bubbles:true}));
    picker = await until(() => loaded(target));
    domUS.push(elapsed(start));
    await frame();
    frameUS.push(elapsed(start));
    if (loaded(target) !== picker || !picker.getClientRects().length ||
        !one('[aria-label="已保存的补充策略"] h3').getClientRects().length) throw new Error("layout");
  }
  await frame();
  return {domUS, frameUS};
}

run().catch(() => ({failed:phase})).then(result =>
  fetch("/capture", {method:"POST", body:JSON.stringify(result)}));
