async function sampleStockControls(mode) {
  const frames = [320,350,360,375,390,400,414,460,480,520,560,599,600,620,640,650,680,700,720,750,768,780,800,815,827,839,850,859,860,861,880,900,915,930,960,980,1000,1024,1040,1060,1080,1100,1120,1140,1152,1160,1175,1190,1200,1210,1220,1240,1260,1280,1300,1320,1350,1366,1400,1440,1500,1536];
  const result = [];
  const panel = stock();
  const canvas = document.createElement("canvas").getContext("2d");
  const input = panel.querySelector('input[type="search"]');
  const more = panel.querySelector('[aria-controls="stock-filter-options"]');
  const bar = panel.querySelector(".stock-toolbar");
  const card = panel.querySelector(".stock-collection");
  const table = () => panel.querySelector(".stock-table");
  for (const state of ["default","selected","filtered","filtered-selected"]) {
    if (state==="filtered") {
      more.click();
      await until(()=>byLabel("库存状态")?.offsetWidth,"missing filter");
      inputValue(byLabel("库存状态"),"pending");
      hit("筛选",panel);
      await until(()=>more.getAttribute("aria-label").includes("（1）") && more.textContent.includes("1") && table()?.querySelectorAll("tbody tr").length===23 &&
        !panel.querySelector(".selection-count"),"filter not applied");
    }
    if (state.endsWith("selected")) {
      table().querySelectorAll("tbody input")[6].click();
      await until(()=>panel.textContent.includes("跨页已选 1 条"),"missing selection");
      // Stress only the space occupied by the counter. The fixture does not
      // need 2,000 actual selections and never submits a batch operation.
      if (mode === "wide") panel.querySelector(".selection-count strong").textContent="2000";
    }
    for (const width of frames) {
      window.frameElement.width=width;
      await until(()=>innerWidth===width,"viewport did not settle");
      // 320 and 780 are the two transitions across the 768px drawer break.
      await delay(mode !== "regular" && (width===320 || width===780) ? 340 : 60);
      if (mode === "wide" && state.endsWith("selected"))
        check(panel.querySelector(".selection-count strong")?.textContent==="2000", "counter changed during resize");
      const headings = [...table().querySelectorAll("thead th")].slice(1).filter(n=>n.getClientRects().length);
      const ranges = headings.map(n=>{
        const range = document.createRange();
        range.selectNodeContents(n);
        return range.getBoundingClientRect();
      });
      const gaps = ranges.slice(1).map((box,i)=>Math.floor(box.left-ranges[i].right));
      const gutter = headings.map((n,i)=>Math.floor(n.getBoundingClientRect().right-ranges[i].right));
      const spill = [...table().querySelectorAll("tbody time")].map(n=>
        Math.ceil(n.getBoundingClientRect().right-n.closest("td").getBoundingClientRect().right));
      const css = getComputedStyle(input);
      canvas.font = css.font;
      const line = canvas.measureText(input.placeholder).width;
      const space = input.clientWidth-parseFloat(css.paddingLeft)-parseFloat(css.paddingRight);
      const boxes = [...bar.querySelectorAll(".stock-heading,.stock-query,.stock-more-filters,.stock-reset,.stock-command-tools button")]
        .map(node=>node.getBoundingClientRect());
      const overlap = boxes.some((a,i)=>boxes.slice(i+1).some(b=>
        a.left < b.right-1 && b.left < a.right-1 && a.top < b.bottom-1 && b.top < a.bottom-1));
      const outer = card.getBoundingClientRect();
      result.push([state,width,Math.round(table().getBoundingClientRect().width),headings.length,
        Math.max(0,document.documentElement.scrollWidth-innerWidth),
        Math.ceil(table().querySelector("thead").getBoundingClientRect().height),
        gaps.length ? Math.min(...gaps) : null, Math.min(...gutter), Math.max(...spill),
        Math.floor(space),Math.ceil(line),Math.ceil(bar.getBoundingClientRect().height),
        Math.ceil(Math.max(...boxes.map(b=>Math.max(b.right-outer.right,outer.left-b.left)))),Number(overlap)]);
    }
  }
  check(!mutations.length, "measuring layout caused a write");
  await originalFetch("/layout",{method:"POST",body:JSON.stringify(result)});
}
