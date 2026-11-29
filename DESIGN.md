# 合成装载器只读约束检查 — 设计与语义

本仓库实现题面 `task/PROMPT.txt` 描述的**离线合成装载器**：只读地检查一组模块图、
版本化导入表、清理顺序与符号转发声明，输出确定的能力绑定、最早取得额外能力的合法
状态，以及由多个等价提供者造成的未证区间。全部逻辑仅依赖 Go 标准库
（`encoding/json`、`fmt`、`sort`、`strconv`、`strings`），**不加载任何 DLL、不创建
进程、不做任何系统调用**。输入只被读取，报告写到标准输出或 `-out` 指定文件。

```
go run ./cmd/syntloader -in fixture.json            # 标准输出，缩进 JSON
go run ./cmd/syntloader -in examples/rich.json -out report.json
go run ./cmd/syntloader -in big.json -mode large    # 强制增量复核
go test ./...
```

## 题面 → 机制 对照

| 题面原文 | 机制 | 代码 |
|---|---|---|
| 普通库和受信库都导出了同名虚拟符号 | 同名导出由多个 provider 提供；能力集来自 `capabilities` 或按 tier 默认（`plain`={load}，`trusted`={load,trust}） | `spec.go` `defaultCapabilities`，`model.go` `capabilities` |
| 模块在导入成功前经历**可延迟**的供应者解析 | 解析从候选起点出发，沿 `forwards` 逐跳前进；只有到达“本地导出”的 provider 才算真正供给（body 优先于转发） | `resolve.go` `walk` |
| 同一转发名在**不同装载域**必须继承**不同能力** | 能力按 `(最终 provider, 起始装载域)` 取；`scopeCapabilities` 可对各域覆盖 | `model.go` `capabilities`，`resolve.go` `computeBinding` |
| **已打开会话固定住一份导入图** | 固定代 `pinnedGeneration` 处的图快照即冻结图；`Bindings` 用它计算，退役不扰动 | `model.go` `genEnv`，`analysis.go` `Analyze` |
| **供应者退役只影响未固定的引用** | 在固定代已 `bound` 的引用是“固定”的（`frozenRefs`，会话持有其供应商，退役不扰）；其余（`unfixedRefs`）才进入逐代扫描 | `analysis.go` `Analyze`（bound→frozen 拆分）、`sweep` |
| **父加载域的拒绝不能被子域中的别名抹去** | `denied` 沿父链继承；拒绝的 provider 不可作为任何跳的目标，别名转发因此失效 | `model.go` `deniedIn` / `eligible` |
| 版本化导入表 | 导入项带 `version`，provider 的 `version` 必须匹配（0 视为通配） | `model.go` `versionOK` |
| 清理顺序 | 阶段按列出顺序执行；阶段内事件并发，小图枚举其全部交错 | `analysis.go` `enumerateSchedules` / `permutations` |
| 输出**确定的能力绑定** | `Bindings`，每项含状态、最终 provider（`bound`）、proven/possible/unproven 能力集与完整证据链 `choices` | `resolve.go` `Binding` |
| **最早可能取得额外能力的合法状态** | 在清理扫描中，按“已应用的退役事件数”最早、且规范化交错字典序最小者，取未固定引用新证明出的能力 | `analysis.go` `ExtraState` / `earlierExtra` |
| 由**多个等价提供者**引起的**未证区间** | 所有解析分支能力的交集=proven，并集=possible，差集=unproven；等价提供者（能力相同）标记 `supplierUnproven` | `resolve.go` `computeBinding` |
| 小图**枚举全部选择和交错**，验证迟绑定冲突与跨域环 | `mode=small`：每阶段全排列；`lateBindingConflicts` 记录供应商/能力分歧；`crossScopeCycles` 记录离开起始域的环 | `analysis.go`，`resolve.go` `crossesScope` |
| 大图按**受影响的绑定代增量复核** | `mode=large`：只重算其证据引用到新退役 provider 的绑定；`trace[].affected/changed` 记录每代 | `analysis.go` `affectedBy` / `simulate` |

## 解析语义要点

1. **起点**：有 `imports` 时，仅这些条目（且通过可见性、拒绝、版本过滤）构成候选起点；
   无 `imports` 时，任何在该域可见、且导出或转发该符号的 provider 都是候选起点。
2. **推进**：若当前 provider 本地导出该符号 → `resolved`（最终=它）；否则取该符号的转发。
   唯一存活后继→前进一步；多个不同后继→`ambiguous` 并对每条分支分别枚举；无后继→`missing`。
3. **环**：以 `(装载域, provider)` 为状态去重，重复即 `cycle`。路径跨域则该环计入
   `crossScopeCycles`。
4. **能力**：由**最终供给者**在其**起始域**下的能力决定，因此同名转发在不同域可继承不同能力。
5. **折叠**：单一起点且唯一最终供给者→`bound`；多个最终供给者能力一致→`ambiguous`
   （供应商未证）；能力不一致→`conflict`（迟绑定冲突），差额即未证区间。

## 输出字段（`Report`）

- `mode`、`scopes`、`symbols`、`generations`、`requestedPin`、`effectivePin`、`hasPin`
- `bindings[]`：每个 `(scope, symbol)` 的确定绑定。
- `frozenRefs[]` / `unfixedRefs[]`：在固定代已确定绑定（冻结）与仍可能被退役扰动（未固定）的引用。
- `unprovenIntervals[]`：未证区间（proven/unproven 能力、相关 provider）。
- `lateBindingConflicts[]`：迟绑定冲突及 `capabilitiesByProvider`。
- `crossScopeCycles[]`：跨域环及其路径（`域/provider` 跳序列）。
- `earliestExtra`：最早额外能力状态（`step`、`stage`、见证交错、基线/额外能力）。
- `trace[]`：未固定引用的逐代增量复核（`generation`、`retired`、`affected`、`changed`）。

## 输入模式

- **最小合成模式**（如仓库 `fixture.json`）：`providers`/`scopes` 为字符串列表，
  `redirects: [[fromIdx,toIdx],...]` 对每个声明符号添加转发，二者构成转发环；
  `pinnedGeneration` 指定冻结代。
- **完整模式**：`providers[]`（`id/tier/version/exports/capabilities/forwards/scopes/scopeCapabilities`）、
  `scopes[]`（`id/parent/denied`）、`imports[]`（`symbol/scope/provider/version`）、
  `cleanupOrder`（阶段数组或扁平列表）、可选顶层 `forwards`。

## 只读保证

`internal/loader` 只 import 标准库的纯计算包，无 `os`/`os/exec`/`syscall`/`unsafe`/`plugin`。
读取输入与写报告的 I/O 仅在 `cmd/syntloader` 中。`TestCLIDoesNoProcessWork` 断言运行后
输入文件字节不变。
