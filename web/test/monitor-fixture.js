// Complete public v3 state for isolated directory transports. Production
// monitor acceptance fixtures use the actual Go handler instead.
export function monitorFixture(target="cpa") {
  const policy={revision:0,configRevision:"fixture",quotaBasis:"sum",sourceScope:"all",sourcePreference:"credentials_first",advanceVersion:1,
    enabled:false,countEnabled:true,quotaEnabled:false,advanceEnabled:false,refreshEnabled:false,cleanupEnabled:false,
    targetCount:10,thresholdPercent:30,intervalMinutes:5,cooldownMinutes:5,roundLimit:5,totalLimit:100,cleanupLimit:5,
    lifetimeMinutes:0,leadMinutes:0,advancePercent:50,preUploadReview:{enabled:false,count:1,intervalSeconds:10}};
  const automation={autoReloginEnabled:false,reloginFirst:false,excludedPlanTypes:[],cooldownMinutes:5};
  return {version:3,editorVersion:3,target,revision:1,enabled:false,configured:false,running:false,
    targets:{sub2api:{configured:false},cpa:{configured:false}},
    automationPolicies:{sub2api:{...automation},cpa:{...automation}},
    inventoryPolicies:{sub2api:{...policy},cpa:{...policy,cpaCleanupMode:"terminal"}}};
}
