  const page = one(".rf-page");
  const reads = () => calls.filter(call => call === "GET runs").length;
  const lastRows = historyRows().map(el=>el.dataset.operationId);
  const previousWrites = mutations.length;
  const failedBefore = reads();
  failHistory=true; hit("读取本地记录",page);
  await until(()=>page.querySelector('[role="alert"]') && button("重新读取",page), "failure never reached UI");
  delayHistoryTarget="sub2api";
  releaseHistory=null;
  hit("重新读取",page);
  await until(()=>releaseHistory,"explicit retry did not start");
  await delay();
  const button1=button("读取本地记录",page), button2=button("重新读取",page);
  const status={
    busy:page.querySelector(".rf-list").getAttribute("aria-busy")==="true",
    update:!!page.querySelector(".rf-update-note[role=status]"),
    locked:button1.disabled && (!button2 || button2.disabled),
    assertedStale:page.querySelector('[role="alert"]')?.textContent.includes("上次读取") || false,
    unchanged:historyRows().map(el=>el.dataset.operationId).join()===lastRows.join(),
    freshRequests:reads()-failedBefore
  };
  button1.click();
  await delay();
  status.repeated=reads()-failedBefore-2;
  releaseHistory();
  await until(()=>!page.querySelector('[role="alert"]') && !button("读取本地记录",page).disabled, "retry not resolved");
  status.recovered=historyRows().map(el=>el.dataset.operationId).join()===lastRows.join();
  status.writes=mutations.length-previousWrites;
  await originalFetch("/layout",{method:"POST",body:JSON.stringify(status)});
  return;
