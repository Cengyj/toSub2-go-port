# 维护时能检查什么，确认后哪些文件发生了变化

[逐项结果](checked.txt) · [暂停与排空的三个反例](cancel/README.md) · [页面读回](view/README.md) · [恢复和降级说明](../../reliability.md#备份恢复与回退顺序)

第 47 版及维护协调器修正后的第 48 版分别与开工版对照，输出的固定字段逐字节相同。每侧使用 Go 竞态检测，串行执行四个包。两份指向测试副本的 [覆盖层](verify.py) 只在构建测试时加入。每侧核对 7 个顶层用例、12 个子用例和 8 行状态。结果按测试名整理，仅保留固定字段。任一遗漏、跳过或失败都会令复核命令失败。这里没有对写入延迟或升级耗时计时。

[调度暂停时的四种唤醒](paused/README.md)覆盖到期、尚未到期、未选中的目标与关闭的策略。

[取样期间释放最后一个请求](snapshot/README.md) · [排空后下载和读取未结记录](reads/README.md)

## 维护期间的读取与修改

[控制台用例](maintenance.gotxt)在本地请求处理器中导入一个合成身份。两端均没有连接。进入维护并确认已排空后，仍能用已认证的请求读回原批次、条目及两端策略与状态。下列 7 个写入入口均在业务处理前返回 HTTP 503、`MAINTENANCE_ACTIVE` 和 `not_accepted`。

- 导入、按条目恢复、选择自动目标，各一次。
- 对 CPA 和 Sub2API 分别保存策略、主动观察，共四次。

检查响应禁止缓存、维护版本和活动计数、库存与回执内容、自动目标的初始版本。部分请求使用空对象，验证的是准入先于处理器校验。未启动调度器或接入外部目标。没有模拟从有活动写者的状态排空。

## 批次回执和在盘格式

[故障注入用例](batch_version.gotxt)按下列顺序核对。

使用两个合成文件，每个文件包含一个不同的库存身份。仅在 Go 测试的私有临时目录注入一次写入失败。每次查看、单项确认或重播均重新创建仓库，复用测试保护器以检验没有重复密封。查询调用控制台 GET 背后的 `Repository.Batch`，没有启动服务、访问网络或使用操作系统凭据。这里模拟本地写入失败后的重开，不测物理断电或 HTTP 延迟。

| 中断位置 | 首次查询 | 单项确认后查询 | 两次查询时的在盘批次 | 按原号原序原字节重放后 |
| --- | --- | --- | --- | --- |
| 第二项保护文件写完且读回，条目收尾写入失败 | partial | complete | schema 2，partial | schema 1，complete |
| 两项条目收尾完成，批次最终发布失败 | complete | complete | schema 2，pending | schema 1，complete |

第一组单项确认成功，第二组条目已完成，重复确认必须返回冲突。预期两组的查询和单项确认均不改变批次文件的字节、文件身份或修改时间。交换两个文件，或仅给第二个文件增加一个空格，均须拒绝且保持原文件。最终核对两个身份、文件和条目序号、材料代际、历史事件、原批次创建时间和输入摘要。表内状态均已在两版核对。

## 既有保护及路径检查

同轮执行项目已有的中断备份恢复、平台保护器隔离和旧账号刷新绑定检查。使用测试替身。旧账号包含输入内容、输入和目标路径、邮箱、授权来源、客户端、两个版本、摘要和目标内容变化十个子用例。没有读写真实钥匙串，也未验证平台密钥跨机器迁移。

## 复现

先按[公共说明](../../probes/README.md#重建各版源码)在隔离目录还原开工版、第 47 版和第 48 版，准备好项目指定的 Go 工具链、模块缓存和竞态检测环境。保持生成的 `OLD`、`FINAL`、`RELEASE` 和 `OUT`。Python 离线检查还覆盖漏项、重复、失败、跳过、错误包和状态值不符。

```bash
PROOF="$D/experiments/maintenance-proof"
(cd "$PROOF" && python3 -B -m unittest -v test_verify.py && python3 -B -O -m unittest -v test_verify.py)
python3 -B -O "$PROOF/verify.py" --before "$OLD" --after "$FINAL" > "$OUT/maintenance.txt"
cmp "$PROOF/checked.txt" "$OUT/maintenance.txt"
python3 -B -O "$PROOF/verify.py" --before "$OLD" --after "$RELEASE" > "$OUT/confirmed-maintenance.txt"
cmp "$PROOF/checked.txt" "$OUT/confirmed-maintenance.txt"
```
