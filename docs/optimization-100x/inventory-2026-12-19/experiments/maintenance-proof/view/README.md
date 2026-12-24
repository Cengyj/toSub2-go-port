# 维护状态的浏览器读回

[Go 覆盖层](maintenance_view.gotxt)使用项目的本地 React、样式、`MaintenanceSettings`、`useMaintenance`、API 解码与轮询器。项目已有的 `inventoryBrowserScenario` 为两次 Chrome 主进程分别准备空配置目录，并只在回环地址提供静态页和断言回执。业务请求由页面内存中的替身响应，浏览器不会访问实际控制台或外部服务。测量范围为维护组件，未覆盖整个设置页的导航或服务端持久化。浏览器使用项目原有的受控时钟，这项检查只判断行为。

| 操作 | 期望结果 |
|---|---|
| 进入维护收到 503，控制台尚未确认写入 | 显示待核实，限制再次提交。自动轮询读到暂停状态后，手动保持维护和退出按钮仍禁用 |
| 明确点击读取核实 | 版本 0，暂停、未确认且没有排空。页面显示待核实，恢复「重新确认保持维护」按钮。此前只提交过一次 |
| 手动保持维护，暂缓应答 | 沿用版本 0，请求保持维护。在等待中重复点击不能重发，不显示已经排空 |
| 版本 1 确认排空，再次主动读取 | 显示已排空，保持维护按钮消失，允许退出。全程恰好两次 POST，均为明确点击 |

第 48 版[两种视口的结果](result.txt)均符合以上行为。控制台的实际 503 及后续读取见[请求取消验证](../cancel/README.md)，这里用与之对应的合成消息核对页面。

## 复现

沿用主实验已经准备的隔离环境、离线 Go 模块缓存、源码副本目录 `OUT/pair` 和 Chrome 可执行文件绝对路径 `CHROME`。在本文件所在目录执行下列命令。两个视口分别为 1280 像素浅色和 390 像素深色。缺少 Chrome 时检查会失败。覆盖层只在当前测试编译时使用。

~~~bash
set -eu
umask 077
VIEW="$PWD"
SRC="$OUT/pair/after"
SPEC="$OUT/maintenance-view-overlay.json"
python3 -B - "$SRC" "$VIEW" "$SPEC" <<'PY'
import json, sys
from pathlib import Path
src, view, spec = map(Path, sys.argv[1:])
target = src.resolve(strict=True) / "internal/console/zz_maintenance_view_test.go"
probe = (view / "maintenance_view.gotxt").resolve(strict=True)
if target.exists() or target.is_symlink() or not probe.is_file():
    raise SystemExit("unexpected overlay path")
with spec.open("x") as stream:
    json.dump({"Replace": {str(target): str(probe)}}, stream)
PY
(
  cd "$SRC"
  GOPROXY=off GOWORK=off go test -mod=readonly -count=1 -timeout=2m -overlay="$SPEC" \
    -run '^TestAuditMaintenanceReadbackInBrowser$' -v ./internal/console -args -upload-browser "$CHROME"
)
~~~
