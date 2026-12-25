// Complete public v3 state for isolated directory transports. Production
// monitor acceptance fixtures use the actual Go handler instead.
export function monitorFixture(target="cpa") {
  const policy={revision:0,configRevision:"fixture",quotaBasis:"sum",sourceScope:"all",sourcePreference:"credentials_first",advanceVersion:1,
    enabled:false,countEnabled:true,quotaEnabled:false,advanceEnabled:false,refreshEnabled:false,cleanupEnabled:false,
    targetCount:10,thresholdPercent:30,intervalMinutes:5,cooldownMinutes:5,roundLimit:5,totalLimit:100,cleanupLimit:5,
    lifetimeMinutes:0,leadMinutes:0,advancePercent:50,preUploadReview:{enabled:false,count:1,intervalSeconds:10}};
  const automation={autoReloginEnabled:false,reloginFirst:false,excludedPlanTypes:[],cooldownMinutes:5};
  return {version:3,editorVersion:3,target,revision:1,cpaRevision:0,enabled:false,configured:false,running:false,
    targets:{sub2api:{configured:false},cpa:{configured:false}},
    automationPolicies:{sub2api:{...automation},cpa:{...automation}},
    inventoryPolicies:{sub2api:{...policy},cpa:{...policy,cpaCleanupMode:"terminal"}}};
}

// Return the live connection revision in the editor, keeping the exact old
// binding on the saved policy in the separate inventory status response.
export function monitorTransport({target,policies,connection}) {
  const state = monitorFixture(target);
  for (const name of ["sub2api","cpa"]) {
    policies[name] = {...state.inventoryPolicies[name],...policies[name]};
    state.targets[name].configured = connection(name).configured;
  }
  state.pipeline={revision:0,available:true,active:false,saveBlocked:false,state:"idle",children:[]};
  function read() {
    const inventoryPolicies = Object.fromEntries(["sub2api","cpa"].map(name =>
      [name,{...policies[name],configRevision:connection(name).revision}]));
    return {...state,configured:state.targets[state.target].configured,inventoryPolicies};
  }
  function save(body) {
    const {target,inventoryPolicy:policy,automationPolicy:automation} = body;
    if (body.version !== 3 || body.revision !== state.revision || typeof body.enabled !== "boolean" ||
        !["sub2api","cpa"].includes(target) || (target==="cpa" ? body.cpaRevision!==state.cpaRevision : Object.hasOwn(body,"cpaRevision")) ||
        typeof automation?.autoReloginEnabled !== "boolean" || typeof automation.reloginFirst !== "boolean" ||
        !Array.isArray(automation.excludedPlanTypes) || !Number.isSafeInteger(automation.cooldownMinutes) ||
        policy?.revision !== policies[target].revision || policy.configRevision !== connection(target).revision ||
        Object.hasOwn(policy,"groupId") || Object.hasOwn(policy,"groupIds") || policy.advanceVersion !== 1 ||
        (target === "cpa" ? !["terminal","upstream_status"].includes(policy.cpaCleanupMode) : Object.hasOwn(policy,"cpaCleanupMode"))) {
      throw new Error("incomplete, stale or cross-target monitor transaction");
    }
    policies[target] = {...policy,revision:policy.revision+1};
    state.target=target;
    state.enabled=body.enabled;
    state.automationPolicies[target]=automation;
    state.revision++;
    return {...read(),inventoryPolicyTarget:target,inventoryPolicy:policies[target]};
  }
  return {state,read,save};
}

export const targetSelect = () => document.querySelector('input[name="pool-monitor-target"]:checked');
export const policyEditor = () => document.querySelector('[aria-label="统一监控策略"]');
export const policySummary = () => policyEditor()?.closest(".inventory-policy-card");
export const scopeSelect = () => policyEditor()?.querySelector('[name="sourceScope"]');
export function checkTarget(label) {
  const group = document.querySelector('[role="radiogroup"][aria-label="目标服务"]');
  const names = [...group.querySelectorAll("input")].map(input => input.value);
  if (!group.offsetWidth || names.join() !== "sub2api,cpa" || targetSelect()?.value !== label.toLowerCase()) throw new Error("wrong target selection");
}
export function targetChoice(name) {
  const target = document.querySelector('input[name="pool-monitor-target"][value="'+name.toLowerCase()+'"]');
  if (!target || target.disabled) throw new Error("target selector unavailable");
  target.focus();
  target.click();
}
