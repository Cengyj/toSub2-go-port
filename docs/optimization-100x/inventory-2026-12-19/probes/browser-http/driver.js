// Loaded before the unmodified production module. All API calls come from App.
(() => {
  "use strict";
  const { n, cycles, itemId, operations } = JSON.parse(document.currentScript.dataset.fixture);
  performance.setResourceTimingBufferSize(4096);
  const original = location.href;
  history.replaceState(null, "", original + "#inventory");
  const one = selector => document.querySelector(selector);
  const all = selector => [...document.querySelectorAll(selector)];
  const mail = i => "item-" + String(i).padStart(9, "0") + "@example.invalid";
  const query = mail(Math.floor(n / 2));
  const frame = () => new Promise(resolve => requestAnimationFrame(resolve));
  const us = value => Math.round(value * 1000);
  const steps = [];
  const result = {n, cycles, steps, outcome:"ok"};
  const demand = ok => { if (!ok) throw new Error("assertion"); };
  function click(selector) {
    const node = one(selector);
    demand(node && !node.disabled && node.getClientRects().length && !node.closest("[inert]"));
    node.focus({preventScroll:true});
    node.click();
  }
  function list(isSearch) {
    const rows = all(".stock-table tbody .stock-identity strong");
    return rows.length === (isSearch ? 1 : 25) &&
      rows.every((row,i) => row.textContent === (isSearch ? query : mail(n-1-i))) &&
      one('.stock-total [aria-label="库存总数 '+n+'"]') &&
      one(".stock-table [data-stock-details]:enabled") &&
      one('.stock-view button[aria-label="搜索凭证"]:enabled') &&
      one(".stock-table tbody input:enabled") &&
      one(".stock-view input[type=search]")?.value === (isSearch ? query : "");
  }
  function runs() {
    const rows = all(".rf-list .rf-item");
    return rows.length === 15 && rows.every((row,i) =>
      row.dataset.operationId === operations[i] && row.dataset.action === "preview" &&
      row.querySelector(".rf-target")?.textContent === "CPA" &&
      row.querySelector(".rf-status")?.textContent === "预览已生成") &&
      Number(one(".rf-overview strong")?.textContent.replace(/\D/g,"")) === n &&
      one('.rf-list[aria-busy="false"]');
  }
  function waitFor(ready) {
    return new Promise((resolve,reject) => {
      const observer = new MutationObserver(check);
      const timeout = setTimeout(() => finish(new Error("driver_deadline")), 16000);
      function finish(error) {
        clearTimeout(timeout);
        observer.disconnect();
        error ? reject(error) : resolve();
      }
      function check() {
        try {
          const warnings = all(".inventory-notice.warning, .rf-error, .stock-empty");
          if (warnings.some(el => el.textContent.includes("状态读取超时"))) {
            finish(new Error("ui_timeout"));
          } else if (ready()) finish();
        } catch (error) { finish(error); }
      }
      observer.observe(document.body, {attributes:true,childList:true,characterData:true,subtree:true});
      check();
    });
  }
  async function measure(cycle, name, act, ready) {
    const start = name === "navigation" ? 0 : performance.now();
    const step = {cycle,name,start_us:us(start)};
    steps.push(step);
    await act();
    await waitFor(ready);
    step.ready_us = us(performance.now()-start);
    await frame();
    await frame();
    step.frame_us = us(performance.now()-start);
    demand(!document.hidden && ready());
  }
  async function run() {
    await measure(-1,"navigation",()=>{},()=>list(false) && one(".connection-status.connected"));
    for (let i=0; i<cycles; i++) {
      await measure(i,"search",async () => {
        const field = one(".stock-view input[type=search]");
        field.focus({preventScroll:true});
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set.call(field,query);
        field.dispatchEvent(new Event("input",{bubbles:true}));
        await waitFor(()=>field.value === query && one(".stock-reset"));
        click('.stock-view button[aria-label="搜索凭证"]');
      },()=>list(true));
      await measure(i,"detail",()=>click(".stock-table [data-stock-details]"),()=>
        one("#stock-account-name")?.textContent === query &&
        one(".stock-detail .stock-identifiers")?.textContent.includes(itemId) &&
        all(".stock-detail .stock-history li").length === 2 &&
        one(".stock-detail .stock-detail-downloads button:enabled"));
      await measure(i,"close",()=>click('.stock-detail [aria-label="关闭凭证详情"]'),
        ()=>!one(".stock-detail") && list(true));
      await measure(i,"runs",()=>click("#inventory-tab-runs"),runs);
      await measure(i,"expand",()=>click(".rf-list .rf-row"),()=>
        one('.rf-item .rf-row[aria-expanded="true"]') &&
        one(".rf-body")?.dataset.operationId === operations[0] &&
        one(".rf-body")?.textContent.includes("本次预览未执行上传"));
      await measure(i,"policy",()=>click("#inventory-tab-policies"),()=>
        one(".policy-target-picker select:enabled")?.value === "cpa" &&
        one('.policy-connection-status[data-configured="true"]') &&
        one(".policy-target-url")?.textContent === "https://audit.invalid");
      await measure(i,"stock",()=>click("#inventory-tab-stock"),()=>list(false));
    }
  }
  async function finish(error) {
    if (error) {
      result.outcome = ["ui_timeout","driver_deadline"].includes(error.message) ? error.message : "driver_error";
      steps.at(-1).failed_us = us(performance.now()) - steps.at(-1).start_us;
    }
    // Resource Timing covers API replies completed by the page. The server
    // independently counts all attempts, including canceled and polled reads.
    for (const step of steps) { step.api_requests=0; step.api_bytes=0; }
    for (const res of performance.getEntriesByType("resource")) {
      const u = new URL(res.name);
      if (u.origin!==location.origin) result.outcome="external_resource";
      if (!u.pathname.startsWith("/api/")) continue;
      const step=steps.findLast(row=>row.start_us<=us(res.startTime));
      step.api_requests++;
      step.api_bytes+=res.encodedBodySize;
    }
    history.replaceState(null,"",original);
    await fetch("/__audit/receipt",{method:"POST",headers:{"Content-Type":"application/json"},
      body:JSON.stringify(result)});
  }
  run().then(()=>finish(null),finish);
})();
