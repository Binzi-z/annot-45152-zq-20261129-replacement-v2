题面见 `task/PROMPT.txt`。仓库包含合成输入和对应的输入检查。

## 实现

只读的合成装载器约束检查，仅用 Go 标准库，无任何 DLL/进程操作：

- `internal/loader/` — 解析（`spec.go`）、图模型（`model.go`）、迟绑定解析（`resolve.go`）、
  大小图分析与增量复核（`analysis.go`）。
- `cmd/syntloader/` — 命令行，读取模块图 JSON，输出确定性报告。
- `examples/` — 示例输入：`rich.json`（冲突/未证区间/最早额外能力）、
  `crosscycle.json`（跨域环）。

```
go run ./cmd/syntloader -in fixture.json          # 或 -in examples/rich.json
go test ./...
```

设计、语义与题面逐条对照见 `DESIGN.md`。
