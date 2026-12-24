// Full reloads replace the production React tree. Only the fixture's phase
// lives in its parent frame; requests and recovery use the production API.
import "../src/main.jsx";
import { accountBulkActions, assertDirectoryType, openAccountBulkMenu, openInventoryRecords } from "./unified-monitor-controls.js";

const stock = () => document.querySelector('.accounts-section:not([hidden])');
const dialog = () => document.querySelector(".inventory-upload-dialog");
const button = (scope, label) => [...(scope?.querySelectorAll("button") || [])].find(node =>
  node.textContent.trim() === label || node.getAttribute("aria-label") === label || node.title === label);
const counts = () => fetch("/fixture/counts?phase=" + (window.parent.writeRecoveryPhase || 0), {cache:"no-store"}).then(res => res.json());

async function until(get, message) {
  for (let n = 0; n < 250; n++) {
    const value = await get();
    if (value) return value;
    await new Promise(resolve => setTimeout(resolve, 20));
  }
  throw new Error(message);
}
async function click(scope, label) {
  (await until(() => {
    const node = button(scope(), label);
    return node && !node.disabled && node;
  }, "missing enabled " + label)).click();
}
function reload(phase) {
  window.parent.writeRecoveryPhase = phase;
  location.reload();
}
function check(condition, message) { if (!condition) throw new Error(message); }

async function run() {
  const fixture = await counts();
  await until(() => stock()?.getAttribute("aria-busy") === "false" && stock().querySelector('tbody tr[data-entry-type="credential"]'), "credential directory unavailable");
  await assertDirectoryType("all");
  check(location.hash === "#accounts" &&
    !document.querySelector(".stock-table") && document.querySelectorAll(".accounts-table").length === 1, "legacy inventory route did not restore the typed directory");
  const phase = window.parent.writeRecoveryPhase || 0;
  const stored = JSON.stringify({...localStorage, ...sessionStorage});
  check(!/synthetic-(access|refresh)|adm_sc_|@example\.test|http:\/\/127\.0\.0\.1:\d+/.test(stored), "stored more than recovery identifiers");
  if (fixture.mode === "quota") {
    await click(() => stock().querySelector('tbody tr[data-entry-type="credential"]'), "上传");
    await click(dialog, "上传 1 条凭证");
    await until(() => dialog()?.querySelector('[aria-label="逐条上传结果"]')?.textContent.includes("上传成功"), "saved CPA upload not presented");
    check(dialog().textContent.includes("额度待核实") && dialog().textContent.includes("管理密钥权限不足"), "quota error missing from successful upload receipt");
    await click(dialog, "关闭");
    await openInventoryRecords("cpa");
    (await until(() => document.querySelector(".rf-item .rf-row"), "missing saved upload record")).click();
    const history = await until(() => document.querySelector(".rf-item--open"), "run detail did not open");
    check(history.textContent.includes("已保存1 条") && history.textContent.includes("额度待核实") &&
      history.querySelector('[aria-label="本轮上传回执"]').textContent.includes("上传成功"), "history lost the saved outcome or quota failure");
  } else if (fixture.mode === "activation") {
    if (!phase) {
      for (const name of ["activation-a", "activation-b"]) {
        stock().querySelector('input[aria-label="选择纯凭证 ' + name + '@example.test"]').click();
      }
      const activationMenu = await openAccountBulkMenu();
      await click(() => activationMenu, "暂停所选凭证");
      await until(() => stock().textContent.includes("提交结果待核实"), "missing uncertain submission");
      return reload(1);
    }
    const results = () => stock().querySelector(".stock-feedback")?.textContent || "";
    if (phase === 1) {
      await click(stock, "核对所选凭证状态");
      await until(() => results().includes(fixture.firstId) && results().includes("已暂停") &&
        stock().textContent.includes("1 条仍待核实"), "lost the successful sibling of a failed read");
      return reload(2);
    }
    if (phase === 2) {
      check(results().includes(fixture.firstId), "partial read was lost across reload");
      await click(stock, "核对所选凭证状态");
      await until(() => results().includes(fixture.secondId) && !button(stock(),"核对所选凭证状态"), "second read did not settle the batch");
      check(results().includes(fixture.firstId) && stock().textContent.includes("2 条当前状态符合目标"), "current-state verification was misreported");
      return reload(3);
    }
    check(!button(stock(),"核对所选凭证状态"), "completed activation remained pending");
  } else {
    if (!phase) {
      await click(() => stock().querySelector('tbody tr[data-entry-type="credential"]'), "上传");
      const target = await until(() => dialog()?.querySelector("select"), "missing upload destination");
      target.value = "sub2api";
      target.dispatchEvent(new Event("change",{bubbles:true}));
      await click(dialog, "上传 1 条凭证");
      if (fixture.mode === "maintenance-admission") {
        await until(() => dialog()?.querySelector('[role="alert"]')?.textContent.includes("维护") &&
          dialog().textContent.includes("未受理") && !button(dialog(),"核对上传回执"), "pre-admission rejection classified as an uncertain write");
        check((await counts()).creates === 0 && !button(stock(),"查看上传回执"), "maintenance left an upload or recovery record");
        const state = await fetch("/api/maintenance",{headers:{"X-Console-Token":"test"}}).then(r=>r.json());
        const resumed = await fetch("/api/maintenance",{method:"POST",headers:{"X-Console-Token":"test","Content-Type":"application/json"},
          body:JSON.stringify({enabled:false,revision:state.revision})});
        check(resumed.ok, "could not resume fixture");
        await click(dialog, "上传 1 条凭证");
        await until(() => dialog()?.querySelector('[aria-label="逐条上传结果"]')?.textContent.includes("上传成功"), "post-maintenance upload unavailable");
      } else {
        const committed = await fetch("/fixture/counts?afterCommit=1", {cache:"no-store"}).then(res => res.json());
        check(committed.committed, "server did not commit before the document reload");
        window.parent.writeRecoveryID = dialog().querySelector(".inventory-upload-operation code").textContent;
        const key = "tosub2.inventory.pending-uploads";
        const [saved] = JSON.parse(sessionStorage.getItem(key));
        const [selection] = saved.items;
        check(saved.id === window.parent.writeRecoveryID && saved.target === "sub2api" && selection.revision > 0 &&
          selection.generation === 1 && selection.state === "available" && selection.scoped === false &&
          Object.keys(selection).sort().join() === "generation,id,revision,scoped,state", "recovery did not retain only the submitted selection evidence");
        // An older tab only recorded item IDs. It must still be able to
        // resolve an interrupted operation without submitting it again.
        if (fixture.mode === "interrupted-receipt") sessionStorage.setItem(key,JSON.stringify([{...saved,items:[{id:selection.id}]}]));
        return reload(1);
      }
    } else if (phase === 1 || (fixture.mode === "interrupted-receipt" && phase === 2)) {
      if (fixture.mode === "upload-reload") {
        // A previous upload can also be opened from a different selection
        // containing the same credential. Its receipt covers only the original picks.
        for (const name of ["upload-reload","other-pick"]) {
          stock().querySelector('input[aria-label="选择纯凭证 ' + name + '@example.test"]').click();
        }
        await click(accountBulkActions, "上传");
        await click(dialog, "查看上传回执");
      } else {
        await click(stock, "查看上传回执");
      }
      await until(() => dialog()?.textContent.includes(window.parent.writeRecoveryID) && dialog().textContent.includes("Sub2API"), "restored a different operation or target");
      if (fixture.mode === "interrupted-receipt" && phase === 1) {
        await until(() => dialog()?.querySelector('[aria-label="逐条上传结果"]')?.textContent.includes("待核实"), "temporary journal read failure was not shown");
        check(button(dialog(),"核对上传回执"), "unconfirmed row discarded its original operation");
        return reload(2);
      }
      await until(() => dialog()?.querySelector('[aria-label="逐条上传结果"]')?.textContent.includes("上传成功"), "recovered receipt lacks the selected outcome");
      check((await counts()).creates === 1 && (await counts()).submissions === 1, "recovery reissued upload");
      if (fixture.mode === "upload-reload") {
        await click(dialog, "关闭");
        check(stock().querySelector('input[aria-label="选择纯凭证 other-pick@example.test"]').checked &&
          !stock().querySelector('input[aria-label="选择纯凭证 upload-reload@example.test"]').checked, "receipt cleared another operation's selection");
      }
      return reload(phase + 1);
    } else {
      check(!button(stock(),"查看上传回执"), "completed upload remained pending");
    }
  }
  await fetch("/capture",{method:"POST",body:JSON.stringify({ok:true})});
}

run().catch(error => fetch("/capture",{method:"POST",body:JSON.stringify({ok:false,error:error.message})}));
